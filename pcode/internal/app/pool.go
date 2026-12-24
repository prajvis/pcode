// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const poolUsage = `pcode pool register --workspace <alias> [--capacity <tasks>]
pcode pool unregister --workspace <alias>
pcode pool list
pcode pool doctor [--json]
pcode pool acquire --repo <slug>[:<alias>] [--repo <slug>[:<alias>] ...] [--wait 30s]
pcode pool add <alias> --repo <slug>[:<alias>] [--repo <slug>[:<alias>] ...]
pcode pool heartbeat <alias> [<alias> ...]
pcode pool grant <alias> <child-conversation>
pcode pool revoke <alias> <child-conversation>
pcode pool release <alias> [<alias> ...] | --all [--clean node_modules,dist,build,coverage]
pcode pool acquire --task <slug> --repo <slug> [--repo <slug> ...] [--token-file <path>] [--wait 30s]
pcode pool add --task <slug> --repo <slug> [--repo <slug> ...] [--token-file <path> | --token <token>]
pcode pool heartbeat --task <slug> [--token-file <path> | --token <token>]
pcode pool recover --task <slug> [--writers-stopped [--confirm <fingerprint>]]
After safe recovery fails, only with explicit user approval: add --force --owner-approved --confirm <fingerprint> to detach without deleting files.
Preview without flags. No cooldown or user approval for safe recovery by the owning conversation.
pcode pool release --task <slug> [--clean node_modules,dist,build,coverage] [--token-file <path> | --token <token>]
Lease commands use CONVERSATION_ID automatically. If absent, supply --conversation-id <id>.
The environment wins over the flag. Only legacy --task leases use tokens.
Default capacity: 3 tasks per worker. Acquire queues FIFO for 30s by default; integers are seconds; --wait 0 fails immediately.
Acquire/add: repeat --base repo=branch to override remote HEAD per repo.
Cleanup is opt-in for named ignored root directories only.
Use PCODE_POOL_TOKEN instead of --token to avoid process listings.
Use pcode repo add to register trusted origins. Explicitly register home aliases.
Use --token-file <private-path> on acquire to save a new token without printing it.
Pass the same --token-file on add, heartbeat or release. Remove it after release.
Managed leases use conversation ownership only. No token or token file.
`

var conversationID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:@/-]{0,255}$`)
var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
var sshRepo = regexp.MustCompile(`^git@[a-zA-Z0-9.-]+:([a-zA-Z0-9_-]+/)+[a-zA-Z0-9_.-]+\.git$`)

type checkout struct {
	Repo, Branch, Path string
	Base               string `json:",omitempty"`
	Origin             string `json:",omitempty"`
	Alias              string `json:",omitempty"`
	Pin                string `json:",omitempty"`
}

type lease struct {
	ConversationID                                        string `json:",omitempty"`
	clean                                                 string
	recovering                                            bool
	Pending                                               []string   `json:",omitempty"` // branches changed by an interrupted add or partial release
	FailedRecovery                                        string     `json:",omitempty"`
	Worktrees                                             []checkout `json:",omitempty"`
	Alias, Workspace, ID, Repo, Task, Branch, Path, Phase string
	Heartbeat                                             time.Time
	TokenHash, Origin                                     string `json:",omitempty"`
	Managed                                               bool   `json:",omitempty"`
	Base                                                  string `json:",omitempty"`
}
type poolState struct {
	Capacity map[string]int
	Cached   map[string]map[string]bool
	Queue    []string
	Members  map[string]slot   // explicit opt-in pinned to Coder workspace ID
	Active   map[string]lease  // task -> lease
	Warm     map[string]string // workspace ID -> last released origin
	Bindings map[string]managedBind
	Refs     map[string]reference `json:",omitempty"`
}

var poolReadOnly = errors.New("read-only snapshot")

// Lock a stable inode: atomic replacement changes the state file inode.
func poolTxn(path string, update func(*poolState) error) error {
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	var s poolState
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		s = poolState{Active: map[string]lease{}, Warm: map[string]string{}}
	} else {
		if err != nil {
			return err
		}
		if err = json.Unmarshal(data, &s); err != nil {
			return err
		}
		if s.Active == nil || s.Warm == nil {
			return fmt.Errorf("invalid pool state")
		}
	}
	if s.Members == nil {
		s.Members = make(map[string]slot)
	}
	if s.Capacity == nil {
		s.Capacity = make(map[string]int)
	}
	if s.Cached == nil {
		s.Cached = make(map[string]map[string]bool)
	}
	if s.Bindings == nil {
		s.Bindings = make(map[string]managedBind)
	}
	if err = update(&s); err == poolReadOnly {
		return nil
	} else if err != nil {
		return err
	}
	return atomicJSON(path, s)
}

func atomicJSON(path string, s any) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pool-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(s)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), path)
}

type poolStatus interface {
	PoolStatus(context.Context, string) (string, string, error)
}
type slot struct{ Alias, Workspace, ID, Status string }

func (a *App) slots(ctx context.Context) ([]slot, error) {
	records, err := a.Reg.List()
	if err != nil {
		return nil, err
	}
	var members map[string]slot
	if err := poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error { members = s.Members; return poolReadOnly }); err != nil {
		return nil, err
	}
	slots := []slot{}
	for _, r := range records {
		member, ok := members[r.Alias]
		if !ok || member.Workspace != r.Workspace || r.Repo != "/home/coder" || infraWorkspace(r.Workspace) {
			continue
		}
		client, err := a.client()
		if err != nil {
			return nil, err
		}
		status, ok := client.(poolStatus)
		if !ok {
			return nil, fmt.Errorf("workspace status unavailable")
		}
		id, state, err := status.PoolStatus(ctx, r.Workspace)
		if err != nil || id == "" || id != member.ID {
			state = "unavailable"
			id = ""
		}
		slots = append(slots, slot{r.Alias, r.Workspace, id, state})
	}
	return slots, nil
}

func (s *poolState) busy(w slot) bool {
	for _, r := range s.Refs {
		if r.Worker.ID == w.ID {
			return true
		}
	}
	for _, l := range s.Active {
		if l.Alias == w.Alias || l.ID == w.ID || l.Workspace == w.Workspace {
			return true
		}
	}
	return false
}

func (l lease) authorize(owner, token string) error {
	if token == "" || l.TokenHash != tokenHash(token) || l.Phase != "active" {
		return errors.New("invalid token or inactive lease")
	}
	if owner == "" || l.ConversationID != owner {
		return errors.New("lease belongs to another conversation or predates conversation binding")
	}
	return nil
}

func tokenHash(token string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(token))) }

// Top-level fields identify the first repo for single-repo clients and old leases.
func (l lease) trees() []checkout {
	if len(l.Worktrees) > 0 {
		return l.Worktrees
	}
	return []checkout{{Repo: l.Repo, Branch: l.Branch, Path: l.Path, Origin: l.Origin}}
}
func (l lease) public() lease {
	l.TokenHash = ""
	l.Worktrees = append([]checkout(nil), l.trees()...)
	l.Origin = ""
	for i := range l.Worktrees {
		l.Worktrees[i].Origin = ""
	}
	return l
}
func combine(existing, extra []checkout) ([]checkout, error) {
	all := append([]checkout(nil), existing...)
	for _, next := range extra {
		for _, old := range all {
			if old.Repo == next.Repo || strings.EqualFold(old.Origin, next.Origin) {
				return nil, fmt.Errorf("duplicate repo in task: %s", next.Repo)
			}
		}
		all = append(all, next)
	}
	return all, nil
}

func (a *App) pool(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "--help" {
		fmt.Fprint(a.out(), poolUsage)
		return nil
	}
	if args[0] == "doctor" && (len(args) == 1 || len(args) == 2 && args[1] == "--json") {
		return a.doctor(ctx)
	}
	if handled, err := a.poolManaged(ctx, args); handled {
		return err
	}
	op := args[0]
	if op == "register" || op == "unregister" {
		return a.membership(ctx, args)
	}
	var task, token, tokenFile, owner string
	var requested []string
	var wait time.Duration
	var clean, confirm string
	var stopped, force, approved bool
	bases := map[string]string{}
	fs := flag.NewFlagSet("pool", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	switch op {
	case "list":
	case "recover":
		fs.StringVar(&confirm, "confirm", "", "")
		fs.BoolVar(&force, "force", false, "")
		fs.BoolVar(&approved, "owner-approved", false, "")
		fs.BoolVar(&stopped, "writers-stopped", false, "")
	case "acquire", "add":
		if op == "acquire" {
			poolWaitFlag(fs, &wait)
		}
		fs.Func("base", "", func(v string) error {
			k, b, ok := strings.Cut(v, "=")
			if !ok || !slug.MatchString(k) || bases[k] != "" || !validBase(b) {
				return errors.New("expected repo=branch")
			}
			bases[k] = b
			return nil
		})
		fs.Func("repo", "", func(value string) error { requested = append(requested, value); return nil })
		if op == "add" {
			fs.StringVar(&token, "token", os.Getenv("PCODE_POOL_TOKEN"), "")
		}
	case "release", "heartbeat":
		if op == "release" {
			fs.StringVar(&clean, "clean", "", "")
		}
		fs.StringVar(&token, "token", os.Getenv("PCODE_POOL_TOKEN"), "")
	default:
		return fmt.Errorf("%s", poolUsage)
	}
	if op != "list" {
		fs.StringVar(&task, "task", "", "")
		fs.StringVar(&owner, "conversation-id", "", "")
		if op != "recover" {
			fs.StringVar(&tokenFile, "token-file", "", "")
		}
	}
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || wait < 0 || op != "list" && !slug.MatchString(task) {
		return fmt.Errorf("%s", poolUsage)
	}
	if op != "list" {
		if id := os.Getenv("CONVERSATION_ID"); id != "" {
			owner = id
		}
		if !conversationID.MatchString(owner) {
			return errors.New("valid conversation ID required: set CONVERSATION_ID or supply --conversation-id when absent")
		}
	}
	path := a.Reg.Path + ".pool.json"
	out := json.NewEncoder(a.out())
	if clean != "" {
		for _, d := range strings.Split(clean, ",") {
			switch d {
			case "node_modules", "dist", "build", "coverage":
			default:
				return fmt.Errorf("unsupported cleanup directory %q", d)
			}
		}
	}
	// Serialize remote operations too: recovery must not overtake a live setup or release.
	if op != "list" {
		lock, err := os.OpenFile(path+"."+task+".lock", os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		defer lock.Close()
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return fmt.Errorf("task operation in progress: %w", err)
		}
	}
	if op == "recover" {
		return a.recoverLease(ctx, path, task, owner, confirm, stopped, force, approved)
	}
	if tokenFile != "" && op != "acquire" {
		b, err := os.ReadFile(tokenFile)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(string(b))
	}
	if op == "heartbeat" || op == "release" {
		return a.updateLease(ctx, path, task, owner, token, op, clean)
	}
	slots, err := a.slots(ctx)
	if err != nil {
		return err
	}
	if op == "list" {
		leases := map[string]lease{}
		view := []workerView{}
		queue := []string{}
		if err := poolTxn(path, func(s *poolState) error {
			for _, w := range slots {
				view = append(view, s.view(w))
			}
			if err := s.pruneQueue(path); err != nil {
				return err
			}
			queue = append(queue, s.Queue...)
			for k, l := range s.Active {
				leases[k] = l.public()
			}
			return poolReadOnly
		}); err != nil {
			return err
		}
		return out.Encode(map[string]any{"slots": view, "leases": leases, "queue": queue})
	}
	if len(requested) == 0 {
		return fmt.Errorf("invalid pool repo")
	}
	var extra []checkout
	if op == "acquire" {
		token = rand.Text()
	}
	for k := range bases {
		if !slices.Contains(requested, k) {
			return errors.New("--base requires a matching --repo")
		}
	}
	var l lease
	if err = a.admit(ctx, path, task, slots, wait, func(s *poolState, slots []slot) error {
		extra = nil
		repos, e := readRepos(a.Reg.Path + ".repos.json")
		if e != nil {
			return e
		}
		for _, repo := range requested {
			origin, ok := repos[repo]
			if strings.Contains(origin, ":prajvis/infra/") {
				return errors.New("use dedicated clusters alias")
			}
			if !ok {
				return fmt.Errorf("unknown repo %q; use pcode repo add", repo)
			}
			name := repo + "-" + task + "-" + rand.Text()[:10]
			extra = append(extra, checkout{Repo: repo, Origin: origin, Base: bases[repo], Branch: "pool/" + name, Path: "/home/coder/wt/" + name})
		}
		if op == "add" {
			l = s.Active[task]
			if err := l.authorize(owner, token); err != nil {
				return err
			}
			if l.Managed {
				return errors.New("managed lease; use alias commands")
			}
			if !matches(slots, l) || !s.enrolled(slot{Alias: l.Alias, Workspace: l.Workspace, ID: l.ID}) {
				return fmt.Errorf("workspace changed or unavailable")
			}
			l.Worktrees, e = combine(l.trees(), extra)
			if e != nil {
				return e
			}
			l.Pending = branches(extra)
			l.Phase = "preparing"
			l.Heartbeat = time.Now().UTC()
			s.Active[task] = l
			return nil
		}
		first := extra[0]
		l = lease{ConversationID: owner, Repo: first.Repo, Origin: first.Origin, Branch: first.Branch, Path: first.Path, Task: task, TokenHash: tokenHash(token), Heartbeat: time.Now().UTC(), Phase: "preparing"}
		l.Worktrees, e = combine(nil, extra)
		if e != nil {
			return e
		}
		if _, exists := s.Active[task]; exists {
			return fmt.Errorf("task already leased: %s", task)
		}
		if len(s.Queue) > 0 && s.Queue[0] != task {
			return errFull
		}
		l, e = s.reserve(slots, l)
		if e != nil || tokenFile == "" {
			return e
		}
		f, e := os.OpenFile(tokenFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		_, e = f.WriteString(token + "\n")
		return errors.Join(e, f.Close())
	}); err != nil {
		return err
	}
	// Lost SSH replies can mean the worktree exists. Never reassign blindly.
	setup := l
	setup.Worktrees = extra
	if err = a.poolGit(ctx, setup, false); err != nil {
		return fmt.Errorf("%s reserved in preparing state; use pcode pool recover --task %s to preview, then retry recovery with --writers-stopped: %w", l.Alias, task, err)
	}
	if err = poolTxn(path, func(s *poolState) error {
		if s.Active[task].ConversationID != owner || s.Active[task].TokenHash != l.TokenHash || s.Active[task].Phase != "preparing" {
			return fmt.Errorf("reservation changed")
		}
		l.Pending = nil
		l.Phase = "active"
		if s.Cached[l.ID] == nil {
			s.Cached[l.ID] = map[string]bool{}
		}
		for _, tree := range extra {
			s.Cached[l.ID][tree.Origin] = true
		}
		l.Heartbeat = time.Now().UTC()
		s.Active[task] = l
		return nil
	}); err != nil {
		return err
	}
	if op == "add" || tokenFile != "" {
		return out.Encode(l.public())
	}
	return out.Encode(struct {
		lease
		Token string
	}{l.public(), token})
}

// Claim release in a short transaction. A crash leaves a visible, non-reusable
// reservation rather than making the workspace available during cleanup.
func (a *App) updateLease(ctx context.Context, path, task, owner, token, op, clean string) error {
	var l lease
	err := poolTxn(path, func(s *poolState) error {
		l = s.Active[task]
		if err := l.authorize(owner, token); err != nil {
			return err
		}
		if l.Managed {
			return errors.New("managed lease; use alias commands")
		}
		if op == "release" {
			l.Phase = "releasing"
		}
		l.Heartbeat = time.Now().UTC()
		s.Active[task] = l
		return nil
	})
	if err != nil || op == "heartbeat" {
		return err
	}
	l.clean = clean
	cleanupErr := a.cleanup(ctx, l)
	err = poolTxn(path, func(s *poolState) error {
		current := s.Active[task]
		if current.ConversationID != owner || current.TokenHash != l.TokenHash || current.Phase != "releasing" {
			return fmt.Errorf("reservation changed")
		}
		if cleanupErr != nil {
			current.Phase = "active"
			s.Active[task] = current
			return nil
		}
		delete(s.Active, task)
		s.Warm[l.ID] = l.Origin
		return nil
	})
	return errors.Join(cleanupErr, err)
}

func (a *App) cleanup(ctx context.Context, l lease) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	slots, err := a.slots(ctx)
	if err != nil {
		return err
	}
	if !matches(slots, l) {
		return fmt.Errorf("workspace changed or unavailable")
	}
	return a.poolGit(ctx, l, true)
}
func matches(slots []slot, l lease) bool {
	for _, w := range slots {
		if w.Alias == l.Alias && w.ID == l.ID && w.Workspace == l.Workspace {
			return true
		}
	}
	return false
}

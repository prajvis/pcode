// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/prajvis/pcode/pcode/internal/registry"
)

type managedBind struct {
	ConversationID string   `json:",omitempty"`
	Alias          string   `json:",omitempty"`
	Task           string   `json:",omitempty"`
	Repo           string   `json:",omitempty"`
	Grants         []string `json:",omitempty"`
}

type repoSpec struct {
	Repo, Alias, Origin, Base string
}

func bindKey(owner, alias string) string { return owner + "\x00" + alias }

func infraWorkspace(workspace string) bool {
	w := strings.TrimSpace(workspace)
	return w == "clusters" || strings.HasSuffix(w, "/clusters") || w == "prajvis/infra" || strings.HasPrefix(w, "prajvis/infra/")
}

func conversationOwner(flag string) (string, error) {
	owner := flag
	if id := os.Getenv("CONVERSATION_ID"); id != "" {
		owner = id
	}
	if !conversationID.MatchString(owner) {
		return "", errors.New("valid conversation ID required: set CONVERSATION_ID or supply --conversation-id when absent")
	}
	return owner, nil
}

func hasTaskFlag(args []string) bool {
	for _, a := range args {
		if a == "--task" || strings.HasPrefix(a, "--task=") {
			return true
		}
	}
	return false
}

func parseRepoSpec(v string) (repoSpec, error) {
	repo, alias, ok := strings.Cut(v, ":")
	if !ok {
		repo, alias = v, v
	}
	if !slug.MatchString(repo) || !usableAlias(alias) {
		return repoSpec{}, fmt.Errorf("invalid managed repo %q; expected repo or repo:alias", v)
	}
	return repoSpec{Repo: repo, Alias: alias}, nil
}

func newManagedTask() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "m" + hex.EncodeToString(b[:]), nil
}

func (l lease) ownedManaged(owner string) bool {
	return l.Managed && owner != "" && l.ConversationID == owner
}
func (s *poolState) dropManaged(task string) {
	for k, b := range s.Bindings {
		if b.Task == task {
			delete(s.Bindings, k)
		}
	}
}

func (s *poolState) aliasBound(alias string) bool {
	for _, b := range s.Bindings {
		if b.Alias == alias {
			return true
		}
	}
	return false
}

func (s *poolState) lookupBind(caller, alias string) (managedBind, bool) {
	if b, ok := s.Bindings[bindKey(caller, alias)]; ok {
		return b, true
	}
	for _, b := range s.Bindings {
		if b.Alias == alias && slices.Contains(b.Grants, caller) {
			return b, true
		}
	}
	for _, l := range s.Active {
		if l.Managed || l.ConversationID != caller {
			continue
		}
		for _, t := range l.trees() {
			if legacyAlias(l, t) == alias {
				return managedBind{ConversationID: caller, Task: l.Task, Repo: t.Repo, Alias: alias}, true
			}
		}
	}
	return managedBind{}, false
}

func legacyAlias(l lease, t checkout) string {
	return "legacy-" + tokenHash(l.Task + "/" + t.Branch)[:12] + "-" + t.Repo
}
func lockFile(path string, exclusive, nonblock bool) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if nonblock {
		how |= syscall.LOCK_NB
	}
	if err = syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (a *App) poolManaged(ctx context.Context, args []string) (bool, error) {
	if len(args) == 0 {
		return false, nil
	}
	op := args[0]
	switch op {
	case "grant", "revoke":
		return true, a.managedGrant(args)
	case "acquire":
		if hasTaskFlag(args[1:]) {
			return false, nil
		}
		return true, a.managedAcquire(ctx, args[1:], false, "")
	case "add":
		if hasTaskFlag(args[1:]) {
			return false, nil
		}
		return true, a.managedAdd(ctx, args[1:])
	case "release":
		if hasTaskFlag(args[1:]) {
			return false, nil
		}
		return true, a.managedRelease(ctx, args[1:])
	case "heartbeat":
		if hasTaskFlag(args[1:]) {
			return false, nil
		}
		return true, a.managedHeartbeat(args[1:])
	default:
		return false, nil
	}
}

func parseManagedFlags(args []string, needWait bool) (requested []string, bases map[string]string, wait time.Duration, ownerFlag, clean string, all bool, rest []string, err error) {
	bases = map[string]string{}
	wait = 0
	fs := flag.NewFlagSet("pool", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Func("repo", "", func(value string) error { requested = append(requested, value); return nil })
	fs.Func("base", "", func(v string) error {
		k, b, ok := strings.Cut(v, "=")
		if !ok || !slug.MatchString(k) || bases[k] != "" || !validBase(b) {
			return errors.New("expected repo=branch")
		}
		bases[k] = b
		return nil
	})
	if needWait {
		poolWaitFlag(fs, &wait)
	}
	fs.StringVar(&ownerFlag, "conversation-id", "", "")
	fs.StringVar(&clean, "clean", "", "")
	fs.BoolVar(&all, "all", false, "")
	var aliasFlag string
	fs.StringVar(&aliasFlag, "alias", "", "")
	if err = fs.Parse(args); err != nil || wait < 0 {
		return nil, nil, 0, "", "", false, nil, fmt.Errorf("%s", poolUsage)
	}
	rest = fs.Args()
	if aliasFlag != "" {
		rest = append([]string{aliasFlag}, rest...)
	}
	return requested, bases, wait, ownerFlag, clean, all, rest, nil
}

func (a *App) resolveSpecs(requested []string, bases map[string]string) ([]repoSpec, error) {
	if len(requested) == 0 {
		return nil, fmt.Errorf("invalid pool repo")
	}
	repos, err := readRepos(a.Reg.Path + ".repos.json")
	if err != nil {
		return nil, err
	}
	seenAlias := map[string]bool{}
	var specs []repoSpec
	for _, raw := range requested {
		spec, err := parseRepoSpec(raw)
		if err != nil {
			return nil, err
		}
		origin, ok := repos[spec.Repo]
		if strings.Contains(origin, ":prajvis/infra/") {
			return nil, errors.New("use dedicated clusters alias")
		}
		if !ok {
			return nil, fmt.Errorf("unknown repo %q; use pcode repo add", spec.Repo)
		}
		if seenAlias[spec.Alias] {
			return nil, fmt.Errorf("duplicate alias %s", spec.Alias)
		}
		seenAlias[spec.Alias] = true
		spec.Origin = origin
		spec.Base = bases[spec.Repo]
		specs = append(specs, spec)
	}
	for k := range bases {
		found := false
		for _, spec := range specs {
			if spec.Repo == k {
				found = true
			}
		}
		if !found {
			return nil, errors.New("--base requires a matching --repo")
		}
	}
	return specs, nil
}

func makeTrees(task string, specs []repoSpec) []checkout {
	var extra []checkout
	for _, spec := range specs {
		name := spec.Repo + "-" + task + "-" + rand.Text()[:10]
		extra = append(extra, checkout{Repo: spec.Repo, Origin: spec.Origin, Base: spec.Base, Branch: "pool/" + name, Path: "/home/coder/wt/" + name, Alias: spec.Alias})
	}
	return extra
}

func (a *App) managedAcquire(ctx context.Context, args []string, adding bool, attach string) error {
	if adding && attach == "" && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		attach = args[0]
		args = args[1:]
	}
	requested, bases, wait, ownerFlag, _, _, rest, err := parseManagedFlags(args, !adding)
	if err != nil {
		return err
	}
	if adding {
		wait = 0
	}
	if adding {
		if attach == "" || len(rest) != 0 {
			return fmt.Errorf("%s", poolUsage)
		}
	} else if len(rest) != 0 {
		return fmt.Errorf("%s", poolUsage)
	}
	owner, err := conversationOwner(ownerFlag)
	if err != nil {
		return err
	}
	specs, err := a.resolveSpecs(requested, bases)
	if err != nil {
		return err
	}
	path := a.Reg.Path + ".pool.json"
	slots, err := a.slots(ctx)
	if err != nil {
		return err
	}
	var l lease
	var extra []checkout

	task := ""
	if adding {
		var bind managedBind
		if err = poolTxn(path, func(s *poolState) error {
			var ok bool
			bind, ok = s.Bindings[bindKey(owner, attach)]
			if !ok {
				return fmt.Errorf("unknown managed alias %s", attach)
			}
			l = s.Active[bind.Task]
			if !l.Managed || l.ConversationID != owner {
				return errors.New("managed add requires the owning conversation")
			}
			return poolReadOnly
		}); err != nil {
			return err
		}
		task = l.Task
	} else {
		task, err = newManagedTask()
		if err != nil {
			return err
		}

	}
	lock, err := lockFile(path+"."+task+".lock", true, true)
	if err != nil {
		return fmt.Errorf("task operation in progress: %w", err)
	}
	defer lock.Close()
	if err = a.admit(ctx, path, task, slots, wait, func(s *poolState, slots []slot) error {
		fresh, e := a.resolveSpecs(requested, bases)
		if e != nil {
			return e
		}
		if !slices.Equal(specs, fresh) {
			return errors.New("repository mapping changed")
		}
		records, e := a.Reg.List()
		if e != nil {
			return e
		}
		for _, spec := range specs {
			for _, r := range records {
				if r.Alias == spec.Alias {
					return fmt.Errorf("alias collision: %s", spec.Alias)
				}
			}
			if _, ok := s.lookupBind(owner, spec.Alias); ok || s.Refs[bindKey(owner, spec.Alias)].Key != "" {
				b, _ := s.lookupBind(owner, spec.Alias)
				if l := s.Active[b.Task]; l.ownedManaged(owner) && l.Phase != "active" {
					return fmt.Errorf("alias %s %s: preview with pcode pool recover --task %s", spec.Alias, l.Phase, l.Task)
				}
				return fmt.Errorf("alias already leased: %s", spec.Alias)
			}
		}
		extra = makeTrees(task, specs)
		if adding {
			cur := s.Active[task]
			if !cur.ownedManaged(owner) {
				return errors.New("managed lease requires owning conversation")
			}
			if cur.Phase != "active" {
				return errors.New("lease is not active")
			}
			if !matches(slots, cur) || s.Bindings[bindKey(owner, attach)].Task != task {
				return errors.New("allocation changed")
			}
			v := s.view(slot{ID: cur.ID, Alias: cur.Alias, Workspace: cur.Workspace})
			if v.Tasks+len(extra) > v.Capacity || len(s.Queue) > 0 {
				return errFull
			}
			for i, t := range extra {
				for _, old := range cur.Worktrees {
					if old.Origin == t.Origin {
						if t.Base != "" && t.Base != old.Base {
							return errors.New("conflicting base")
						}
						extra[i].Pin = old.Pin
						extra[i].Base = old.Base
					}
				}
			}
			l = cur
			l.Worktrees = append(cur.Worktrees, extra...)
			l.Pending = branches(extra)
			l.Phase = "preparing"
			l.Heartbeat = time.Now().UTC()
			s.Active[task] = l
			for _, t := range extra {
				s.Bindings[bindKey(owner, t.Alias)] = managedBind{ConversationID: owner, Alias: t.Alias, Task: task, Repo: t.Repo}
			}
			return nil
		}
		if s.maxCapacity(slots) < len(extra) {
			return fmt.Errorf("impossible pool group")
		}
		first := extra[0]
		l = lease{ConversationID: owner, Managed: true, Repo: first.Repo, Origin: first.Origin, Branch: first.Branch, Path: first.Path, Task: task, Heartbeat: time.Now().UTC(), Phase: "preparing"}
		l.Worktrees = extra
		if len(s.Queue) > 0 && s.Queue[0] != task {
			return errFull
		}
		l, e = s.reserve(slots, l)
		if e != nil {
			return e
		}
		if s.Bindings == nil {
			s.Bindings = map[string]managedBind{}
		}
		for _, t := range l.trees() {
			s.Bindings[bindKey(owner, t.Alias)] = managedBind{ConversationID: owner, Alias: t.Alias, Task: task, Repo: t.Repo}
		}
		return nil
	}); err != nil {
		return err
	}
	setup := l
	setup.Worktrees = extra
	pins, err := a.poolGitPins(ctx, setup, false)
	if err != nil {
		return fmt.Errorf("%s reserved in preparing state; use pcode pool recover --task %s to preview, then retry recovery with --writers-stopped: %w", l.Alias, task, err)
	}
	if err = poolTxn(path, func(s *poolState) error {
		if !s.Active[task].ownedManaged(owner) || s.Active[task].Phase != "preparing" {
			return fmt.Errorf("reservation changed")
		}
		l.Pending = nil
		l.Phase = "active"
		l.Heartbeat = time.Now().UTC()
		for _, tree := range extra {
			id := l.ID
			if s.Cached[id] == nil {
				s.Cached[id] = map[string]bool{}
			}
			s.Cached[id][tree.Origin] = true
		}
		// Keep trees placed during reservation, including slot assignment.
		cur := s.Active[task]
		l.Worktrees = cur.trees()
		for i, t := range l.Worktrees {
			if pins[t.Origin] != "" {
				l.Worktrees[i].Pin = pins[t.Origin]
			}
		}
		s.Active[task] = l
		return nil
	}); err != nil {
		return err
	}
	return json.NewEncoder(a.out()).Encode(l.public())
}

func (a *App) managedAdd(ctx context.Context, args []string) error {
	return a.managedAcquire(ctx, args, true, "")
}

func (a *App) managedHeartbeat(args []string) error {
	_, _, _, ownerFlag, _, _, rest, err := parseManagedFlags(args, false)
	if err != nil || len(rest) == 0 {
		return fmt.Errorf("%s", poolUsage)
	}
	owner, err := conversationOwner(ownerFlag)
	if err != nil {
		return err
	}
	path := a.Reg.Path + ".pool.json"
	for _, alias := range rest {
		if err := a.touchManaged(path, owner, alias, true); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) touchManaged(path, caller, alias string, ownerOnly bool, expected ...string) error {
	var bind managedBind
	if err := poolTxn(path, func(s *poolState) error {
		var ok bool
		bind, ok = s.lookupBind(caller, alias)
		if !ok {
			return fmt.Errorf("unknown managed alias %s", alias)
		}
		if len(expected) > 0 && expected[0] != bind.Task {
			return errors.New("alias changed")
		}
		if ownerOnly && bind.ConversationID != caller {
			return errors.New("managed mutation requires the owning conversation")
		}
		return poolReadOnly
	}); err != nil {
		return err
	}
	if ownerOnly {
		lock, err := lockFile(path+"."+bind.Task+".lock", false, false)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	return poolTxn(path, func(s *poolState) error {
		live, ok := s.lookupBind(caller, alias)
		cur := s.Active[bind.Task]
		if !ok || live.Task != bind.Task || cur.Phase != "active" || cur.ConversationID != live.ConversationID {
			return errors.New("inactive binding")
		}
		cur.Heartbeat = time.Now().UTC()
		s.Active[bind.Task] = cur
		return nil
	})
}

func (a *App) managedRelease(ctx context.Context, args []string) error {
	_, _, _, ownerFlag, clean, all, rest, err := parseManagedFlags(args, false)
	if err != nil {
		return err
	}
	if clean != "" {
		for _, d := range strings.Split(clean, ",") {
			switch d {
			case "node_modules", "dist", "build", "coverage":
			default:
				return fmt.Errorf("unsupported cleanup directory %q", d)
			}
		}
	}
	owner, err := conversationOwner(ownerFlag)
	if err != nil {
		return err
	}
	path := a.Reg.Path + ".pool.json"
	var aliases []string
	if all {
		if len(rest) != 0 {
			return fmt.Errorf("%s", poolUsage)
		}
		if err = poolTxn(path, func(s *poolState) error {
			for _, b := range s.Bindings {
				if b.ConversationID == owner {
					aliases = append(aliases, b.Alias)
				}
			}
			return poolReadOnly
		}); err != nil {
			return err
		}
		slices.Sort(aliases)
	} else {
		aliases = rest
	}
	if len(aliases) == 0 {
		return fmt.Errorf("%s", poolUsage)
	}
	var first error
	for _, alias := range aliases {
		if err := a.releaseManagedAlias(ctx, path, owner, alias, clean); err != nil {
			first = errors.Join(first, fmt.Errorf("%s: %w", alias, err))
		}
	}
	return first
}

func (a *App) releaseManagedAlias(ctx context.Context, path, owner, alias, clean string) error {
	var bind managedBind
	var l lease
	if err := poolTxn(path, func(s *poolState) error {
		var ok bool
		bind, ok = s.Bindings[bindKey(owner, alias)]
		if !ok {
			if _, granted := s.lookupBind(owner, alias); granted {
				return errors.New("granted conversations cannot release")
			}
			return fmt.Errorf("unknown managed alias %s", alias)
		}
		l = s.Active[bind.Task]
		if !l.Managed || l.ConversationID != owner {
			return errors.New("managed release requires the owning conversation")
		}
		return poolReadOnly
	}); err != nil {
		return err
	}
	lock, err := lockFile(path+"."+bind.Task+".lock", true, false)
	if err != nil {
		return err
	}
	defer lock.Close()
	var tree checkout
	err = poolTxn(path, func(s *poolState) error {
		cur := s.Active[bind.Task]
		if !cur.ownedManaged(owner) {
			return errors.New("managed lease requires owning conversation")
		}
		found := false
		for _, t := range cur.trees() {
			if t.Alias == alias {
				tree = t
				found = true
			}
		}
		if cur.Phase != "active" {
			return fmt.Errorf("lease %s: preview with pcode pool recover --task %s", cur.Phase, cur.Task)
		}
		if !found {
			return fmt.Errorf("unknown managed alias %s", alias)
		}
		cur.Pending = []string{tree.Branch}
		cur.Phase = "releasing"
		cur.Heartbeat = time.Now().UTC()
		s.Active[bind.Task] = cur
		return nil
	})
	if err != nil {
		return err
	}
	rel := l
	rel.clean = clean
	rel.Worktrees = []checkout{tree}

	cleanupErr := a.cleanup(ctx, rel)
	err = poolTxn(path, func(s *poolState) error {
		current := s.Active[bind.Task]
		if !current.ownedManaged(owner) {
			return fmt.Errorf("reservation changed")
		}
		current.Pending = nil
		if cleanupErr != nil {
			current.Phase = "active"
			s.Active[bind.Task] = current
			return nil
		}
		remain := []checkout{}
		for _, t := range current.trees() {
			if t.Alias != alias {
				remain = append(remain, t)
			}
		}
		delete(s.Bindings, bindKey(owner, alias))
		if len(remain) == 0 {
			delete(s.Active, bind.Task)
			s.dropManaged(bind.Task)
			if rel.ID != "" {
				s.Warm[rel.ID] = tree.Origin
			}

			return nil
		}
		current.Worktrees = remain
		current.Phase = "active"
		current.Heartbeat = time.Now().UTC()
		first := remain[0]
		current.Repo, current.Origin, current.Branch, current.Path = first.Repo, first.Origin, first.Branch, first.Path
		s.Active[bind.Task] = current
		return nil
	})
	return errors.Join(cleanupErr, err)
}

func (a *App) managedGrant(args []string) error {
	op := args[0]
	_, _, _, ownerFlag, _, _, rest, err := parseManagedFlags(args[1:], false)
	if err != nil || len(rest) != 2 {
		return fmt.Errorf("%s", poolUsage)
	}
	alias, child := rest[0], rest[1]
	if !usableAlias(alias) || !conversationID.MatchString(child) {
		return fmt.Errorf("%s", poolUsage)
	}
	owner, err := conversationOwner(ownerFlag)
	if err != nil {
		return err
	}
	if child == owner {
		return errors.New("cannot grant to the owning conversation")
	}
	path := a.Reg.Path + ".pool.json"
	return poolTxn(path, func(s *poolState) error {
		bind, ok := s.Bindings[bindKey(owner, alias)]
		if !ok {
			return fmt.Errorf("unknown managed alias %s", alias)
		}
		l := s.Active[bind.Task]
		if !l.Managed || l.ConversationID != owner || l.Phase != "active" {
			return errors.New("grant requires an active owned lease")
		}
		if op == "grant" {
			if _, exists := s.lookupBind(child, alias); exists || s.Refs[bindKey(child, alias)].Key != "" {
				return fmt.Errorf("alias collision: %s", alias)
			}
			if !slices.Contains(bind.Grants, child) {
				bind.Grants = append(bind.Grants, child)
			}
		} else {
			bind.Grants = slices.DeleteFunc(bind.Grants, func(id string) bool { return id == child })
		}
		s.Bindings[bindKey(owner, alias)] = bind
		return nil
	})
}

func (a *App) poolMembers() (map[string]slot, error) {
	var members map[string]slot
	err := poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error {
		members = s.Members
		return poolReadOnly
	})
	return members, err
}

func (a *App) isPoolWorkspace(workspace string, members map[string]slot) bool {
	for _, m := range members {
		if m.Workspace == workspace || strings.HasSuffix(workspace, "/"+m.Workspace) || strings.HasSuffix(m.Workspace, "/"+workspace) {
			return true
		}
	}
	return false
}

func managedThreadAlias(owner, alias string) string {
	return "m" + tokenHash(owner)[:10] + "-" + alias
}

func (a *App) beginManagedUse(alias string) (func(), error) {
	if alias == "" {
		return nil, nil
	}
	if _, err := a.Reg.Get(alias); err == nil {
		return nil, nil
	}
	owner, err := conversationOwner("")
	if err != nil {
		return nil, nil
	}
	path := a.Reg.Path + ".pool.json"
	var bind managedBind
	if e := poolTxn(path, func(s *poolState) error {
		bind, _ = s.lookupBind(owner, alias)
		return poolReadOnly
	}); e != nil {
		return nil, e
	}
	if bind.Task == "" {
		return nil, nil
	}
	lock, err := lockFile(path+"."+bind.Task+".lock", false, false)
	if err != nil {
		return nil, err
	}
	if err = a.touchManaged(path, owner, alias, false, bind.Task); err != nil {
		lock.Close()
		return nil, err
	}
	return func() { lock.Close() }, nil
}

func (a *App) lookup(alias string) (registry.Record, error) {
	rec, err := a.Reg.Get(alias)
	members, merr := a.poolMembers()
	if merr != nil {
		return registry.Record{}, merr
	}
	if err == nil {

		if _, member := members[alias]; member || a.isPoolWorkspace(rec.Workspace, members) {
			return registry.Record{}, fmt.Errorf("direct pool workspace access is not allowed: %s", alias)
		}
		return rec, nil
	}
	owner, oerr := conversationOwner("")
	if oerr != nil {
		return registry.Record{}, err
	}
	path := a.Reg.Path + ".pool.json"
	var bind managedBind
	var tree checkout
	var l lease
	if e := poolTxn(path, func(s *poolState) error {
		var ok bool
		bind, ok = s.lookupBind(owner, alias)
		if !ok {
			return err
		}
		l = s.Active[bind.Task]
		for _, t := range l.trees() {
			if t.Alias == alias || !l.Managed && legacyAlias(l, t) == alias {
				tree = t
			}
		}
		if l.Phase != "active" || tree.Path == "" {
			return fmt.Errorf("unknown managed alias %s", alias)
		}
		return poolReadOnly
	}); e != nil {
		return registry.Record{}, e
	}
	if e := a.verifyWorker(context.Background(), slot{Workspace: l.Workspace, ID: l.ID}); e != nil {
		return registry.Record{}, e
	}
	cli := "cursor"
	if rec, e := a.Reg.Get(l.Alias); e == nil && rec.AICLI != "" {
		cli = rec.AICLI
	}
	return registry.Record{Alias: managedThreadAlias(bind.Task, alias), Workspace: l.Workspace, Repo: tree.Path, AICLI: cli}, nil
}

func (a *App) managedListRows() ([]registry.Record, error) {
	owner, err := conversationOwner("")
	if err != nil {
		return nil, nil
	}
	var rows []registry.Record
	err = poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error {
		for _, r := range s.Refs {
			if r.Owner == owner {
				rows = append(rows, registry.Record{Alias: r.Alias, Workspace: r.Worker.Workspace, Repo: r.URL, AICLI: "read-only"})
			}
		}
		for _, l := range s.Active {
			if !l.Managed && l.ConversationID == owner {
				for _, t := range l.trees() {
					rows = append(rows, registry.Record{Alias: legacyAlias(l, t), Workspace: l.Workspace, Repo: t.Path, AICLI: "cursor"})
				}
			}
		}
		seen := map[string]bool{}
		for _, b := range s.Bindings {
			if b.ConversationID != owner && !slices.Contains(b.Grants, owner) {
				continue
			}
			if seen[b.Alias] {
				continue
			}
			l := s.Active[b.Task]
			for _, t := range l.trees() {
				if t.Alias != b.Alias {
					continue
				}
				rows = append(rows, registry.Record{Alias: b.Alias, Workspace: l.Workspace, Repo: t.Path, AICLI: "cursor"})
				seen[b.Alias] = true
			}
		}
		return poolReadOnly
	})
	slices.SortFunc(rows, func(a, b registry.Record) int { return strings.Compare(a.Alias, b.Alias) })
	return rows, err
}

func (a *App) mutatePermanent(alias string, change func() error) error {
	if err := a.Reg.Ensure(); err != nil {
		return err
	}
	return poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error {
		if _, ok := s.Members[alias]; ok {
			return errors.New("unregister worker first")
		}
		for _, r := range s.Refs {
			if r.Alias == alias {
				return errors.New("reference collision")
			}
		}
		if s.aliasBound(alias) {
			return fmt.Errorf("alias collision: %s", alias)
		}
		if e := change(); e != nil {
			return e
		}
		return poolReadOnly
	})
}

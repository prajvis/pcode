// SPDX-License-Identifier: Apache-2.0
package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/prajvis/pcode/pcode/internal/config"
	"github.com/prajvis/pcode/pcode/internal/execx"
	"regexp"
	"strings"
)

type reference struct {
	Owner, Alias, URL, Key string
	Worker                 slot
}

var githubURL = regexp.MustCompile(`^https://github\.com/[a-zA-Z0-9_-]+/[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func shellArgs(script string, args ...string) string {
	cmd := "bash -c " + execx.BashQuote("set -euo pipefail\n"+script) + " pcode"
	for _, arg := range args {
		cmd += " " + execx.BashQuote(arg)
	}
	return cmd
}
func (a *App) onWorker(ctx context.Context, w slot, cmd string) error {
	if e := a.verifyWorker(ctx, w); e != nil {
		return e
	}
	sess, e := a.dial(ctx, w.Workspace)
	if e != nil {
		return e
	}
	defer sess.Close()
	return sess.Run(ctx, cmd, a.out(), a.err())
}
func (a *App) verifyWorker(ctx context.Context, w slot) error {
	c, e := a.client()
	if e != nil {
		return e
	}
	status, ok := c.(poolStatus)
	if !ok {
		return errors.New("workspace status unavailable")
	}
	id, _, e := status.PoolStatus(ctx, w.Workspace)
	if e != nil || id == "" || id != w.ID {
		return errors.New("worker identity changed")
	}
	return nil
}
func (a *App) reader(ctx context.Context, origin string) (slot, error) {
	slots, e := a.slots(ctx)
	if e != nil {
		return slot{}, e
	}
	var best slot
	score := -1
	e = poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error {
		for _, w := range slots {
			if !s.enrolled(w) || w.Status != "running" {
				continue
			}
			n := 0
			if s.Cached[w.ID][origin] {
				n++
			}
			if n > score {
				best = w
				score = n
			}
		}
		if score < 0 {
			return errors.New("no running pool worker")
		}
		return poolReadOnly
	})
	return best, e
}

const externalScript = `
umask 077
root=/home/coder/external
[[ ! -L $root && $1 =~ ^[a-f0-9]{64}$ ]]
repo=$root/$1
[[ ! -L $repo ]]
if [[ $2 = clone ]]; then
 mkdir -p "$root"; mkdir "$repo"
 trap 'rm -rf -- "$repo"' ERR
 GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 git -c http.followRedirects=false clone --bare --no-tags -- "$3" "$repo"
else
 if [[ ! -e $repo ]]; then exit 0; fi
 [[ $(git --git-dir="$repo" config --local remote.origin.url) = "$3" && $(git --git-dir="$repo" rev-parse --is-bare-repository) = true ]]
 rm -rf -- "$repo"
fi`

func (a *App) external(ctx context.Context, alias, url string, remove bool) (bool, error) {
	owner, e := conversationOwner("")
	if e != nil && remove {
		return false, nil
	}
	if e != nil {
		return true, e
	}
	if !remove && (!githubURL.MatchString(url) || strings.Contains(url, "..") || !usableAlias(alias)) {
		return true, errors.New("expected pcode clone https://github.com/owner/repository alias")
	}
	key := bindKey(owner, alias)
	path := a.Reg.Path + ".pool.json"
	lock, e := lockFile(path+".ref-"+tokenHash(key), true, false)
	if e != nil {
		return true, e
	}
	defer lock.Close()
	var r reference
	op := "remove"
	if !remove {
		op = "clone"
		w, e := a.reader(ctx, url)
		if e != nil {
			return true, e
		}
		r = reference{owner, alias, url, tokenHash(key + rand.Text()), w}
	}
	e = poolTxn(path, func(s *poolState) error {
		if remove {
			r = s.Refs[key]
			return poolReadOnly
		}
		if _, ok := s.lookupBind(owner, alias); ok || s.Refs[key].Key != "" || !s.enrolled(r.Worker) {
			return errors.New("alias occupied or worker changed")
		}
		if _, e := a.Reg.Get(alias); e == nil {
			return errors.New("permanent alias exists")
		}
		repos, e := readRepos(a.Reg.Path + ".repos.json")
		if e != nil {
			return e
		}
		if repos[alias] != "" {
			return errors.New("registered repo exists")
		}
		if s.Refs == nil {
			s.Refs = map[string]reference{}
		}
		s.Refs[key] = r
		return nil
	})
	if e != nil {
		return true, e
	}
	if r.Key == "" {
		return false, nil
	}
	e = a.onWorker(ctx, r.Worker, shellArgs(externalScript, r.Key, op, r.URL))
	if e != nil || !remove {
		return true, e
	}
	return true, poolTxn(path, func(s *poolState) error {
		if s.Refs[key] != r {
			return errors.New("reference changed")
		}
		delete(s.Refs, key)
		return nil
	})
}

// Only a private export is mounted. Never mount the checkout, .git, home or sockets.
const readScript = `
umask 077
export GIT_TERMINAL_PROMPT=0
snap=$(mktemp -d /home/coder/.pcode-read.XXXXXXXX)
volume=
cleanup(){ rm -rf -- "$snap"; if [[ -n $volume ]]; then docker volume rm "$volume" >/dev/null; fi; }
trap cleanup EXIT
volume=$(docker volume create)
mkdir "$snap/src"
case $1 in
 tree) [[ ! -L $2 && -d $2 ]]; tar -C "$2" --exclude=.git -cf - . | tar --no-same-owner -xf - -C "$snap/src" ;;
 external) [[ $2 =~ ^[0-9a-f]{64}$ ]]; repo=/home/coder/external/$2; [[ ! -L $repo && ! -L /home/coder/external && $(git --git-dir="$repo" config --local remote.origin.url) = "$5" ]]; git --git-dir="$repo" archive --format=tar "$3" | tar -xf - -C "$snap/src" ;;
 remote) git init -q --bare "$snap/repo"; git --git-dir="$snap/repo" fetch -q --no-tags --depth=1 -- "$2" "$3"; git --git-dir="$snap/repo" archive --format=tar FETCH_HEAD | tar -xf - -C "$snap/src" ;;
 *) exit 1;;
esac
tar -C "$snap/src" -cf - . | docker run -i --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges --mount "type=volume,src=$volume,dst=/src" alpine:3.22 sh -ec 'cd /src; tar -xf - --no-same-owner; chmod -R a+rX .'
docker run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges --pids-limit 64 --memory 512m --cpus 1 --user "$(id -u):$(id -g)" --mount "type=volume,src=$volume,dst=/src,readonly" -w /src alpine:3.22 sh -ec "$4"`

func (a *App) readSnapshot(ctx context.Context, alias string, args []string) error {
	ref := "HEAD"
	if len(args) == 3 && args[0] == "--ref" && validBase(args[1]) {
		ref = args[1]
		args = args[2:]
	}
	if len(args) != 1 || !config.ValidAlias(alias) {
		return errors.New("pcode <alias> read [--ref branch] 'command'")
	}
	owner, e := conversationOwner("")
	if e != nil {
		return e
	}
	key := bindKey(owner, alias)
	path := a.Reg.Path + ".pool.json"
	lock, e := lockFile(path+".ref-"+tokenHash(key), false, false)
	if e != nil {
		return e
	}
	defer lock.Close()
	var r reference
	var b managedBind
	e = poolTxn(path, func(s *poolState) error { r = s.Refs[key]; b, _ = s.lookupBind(owner, alias); return poolReadOnly })
	if e != nil {
		return e
	}
	if r.Key != "" {
		return a.onWorker(ctx, r.Worker, shellArgs(readScript, "external", r.Key, ref, args[0], r.URL))
	}
	if b.Task != "" && ref == "HEAD" {
		done, e := a.beginManagedUse(alias)
		if e != nil {
			return e
		}
		if done == nil {
			return errors.New("alias changed")
		}
		defer done()
		var l lease
		var tree string
		e = poolTxn(path, func(s *poolState) error {
			live, ok := s.lookupBind(owner, alias)
			if !ok || live.Task != b.Task {
				return errors.New("alias changed")
			}
			l = s.Active[b.Task]
			for _, t := range l.trees() {
				if t.Alias == alias || !l.Managed && legacyAlias(l, t) == alias {
					tree = t.Path
				}
			}
			return poolReadOnly
		})
		if e != nil {
			return e
		}
		if tree == "" {
			return errors.New("missing tree")
		}
		return a.onWorker(ctx, slot{ID: l.ID, Workspace: l.Workspace}, shellArgs(readScript, "tree", tree, ref, args[0]))
	}
	if b.Task != "" {
		alias = b.Repo
	}
	repos, e := readRepos(a.Reg.Path + ".repos.json")
	if e != nil {
		return e
	}
	origin := repos[alias]
	if origin == "" || strings.Contains(origin, ":prajvis/infra/") {
		return fmt.Errorf("unknown or dedicated repo %s", alias)
	}
	w, e := a.reader(ctx, origin)
	if e != nil {
		return e
	}
	return a.onWorker(ctx, w, shellArgs(readScript, "remote", origin, ref, args[0]))
}
func usableAlias(alias string) bool {
	return !strings.HasPrefix(alias, "legacy-") && config.ValidAlias(alias) && alias != "pool" && alias != "repo" && alias != "clone" && alias != "remove" && alias != "list" && alias != "add" && alias != "create" && alias != "clusters"
}

// Doctor observes current state only. Never prune or refresh an index.
const inspectScript = `
export GIT_OPTIONAL_LOCKS=0
for d in /home/coder/{wt,repos,external}/* /home/coder/*; do
 [[ -d $d && ! -L $d ]] || continue
 case "$d" in
 /home/coder/external/*) printf 'external\t%s\n' "$d";continue;;
 /home/coder/wt/*|/home/coder/repos/*) ;;
 *) [[ -e $d/.git ]] || continue;; esac
 branch=$(git -C "$d" symbolic-ref -q --short HEAD || echo detached)
 changes=$(git -C "$d" -c core.fsmonitor=false status --porcelain --ignored --ignore-submodules=all 2>/dev/null) && dirty=clean || dirty=unknown
 [[ -z $changes ]] || dirty=dirty
 published=unconfirmed
 if git -C "$d" rev-parse --verify HEAD >/dev/null 2>&1 && [[ -n $(git -C "$d" branch -r --contains HEAD 2>/dev/null) ]]; then published=tracked;fi
 printf '%s\t%s\t%s\t%s\n' "$d" "$branch" "$dirty" "$published"
done`

func (a *App) doctor(ctx context.Context) error {
	slots, e := a.slots(ctx)
	if e != nil {
		return e
	}
	regs, e := a.Reg.List()
	if e != nil {
		return e
	}
	repos, e := readRepos(a.Reg.Path + ".repos.json")
	if e != nil {
		return e
	}
	var state poolState
	e = poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error { state = *s; return poolReadOnly })
	if e != nil {
		return e
	}
	out := map[string]any{}
	for _, w := range slots {
		findings := []string{}
		paths := map[string]string{}
		for _, l := range state.Active {
			if l.Alias != w.Alias {
				continue
			}
			for _, t := range l.trees() {
				paths[t.Path] = t.Branch
			}
			findings = append(findings, fmt.Sprintf("%s %s %s", l.Task, l.ConversationID, l.Phase))
		}
		for _, r := range state.Refs {
			if r.Worker.ID == w.ID {
				paths["/home/coder/external/"+r.Key] = "reference"
			}
		}
		for _, r := range regs {
			if r.Workspace == w.Workspace && r.Alias != w.Alias {
				findings = append(findings, "direct alias: "+r.Alias)
			}
		}
		if w.Status == "running" {
			sess, err := a.dial(ctx, w.Workspace)
			var buf strings.Builder
			if err == nil {
				err = sess.Run(ctx, shellArgs(inspectScript), &buf, a.err())
				sess.Close()
			}
			if err != nil {
				findings = append(findings, "inspection failed: "+err.Error())
			} else {
				for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
					fields := strings.Split(line, "\t")
					if len(fields) < 2 {
						continue
					}
					if fields[0] == "external" {
						fields = []string{fields[1], "reference"}
					}
					p := fields[0]
					branch, ok := paths[p]
					delete(paths, p)
					if !ok && strings.HasPrefix(p, "/home/coder/repos/") && repos[strings.TrimPrefix(p, "/home/coder/repos/")] != "" {
						ok = true
					}
					if !ok {
						findings = append(findings, "unmanaged: "+p)
					} else if branch != "" && fields[1] != branch {
						findings = append(findings, "branch mismatch: "+p)
					}
					if len(fields) == 4 && (fields[2] != "clean" || fields[3] != "tracked") {
						findings = append(findings, line)
					}
				}
				for p := range paths {
					findings = append(findings, "missing: "+p)
				}
			}
		}
		out[w.Alias] = map[string]any{"worker": state.view(w), "findings": findings}
	}
	return json.NewEncoder(a.out()).Encode(out)
}

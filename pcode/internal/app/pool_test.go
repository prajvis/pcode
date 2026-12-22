// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/prajvis/pcode/pcode/internal/remote"
)

type poolClient struct{ remote.Client }

func (poolClient) PoolStatus(_ context.Context, w string) (string, string, error) {
	return w, "running", nil
}
func (poolClient) EnsureRunning(context.Context, string) error              { return nil }
func (poolClient) CreateWorkspace(context.Context, remote.CreateSpec) error { return nil }

func TestPoolLifecycle(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "test-conversation")
	sess := &fakeSession{}
	a, out, _ := testApp(t, sess)
	a.Client = poolClient{}
	run := func(ok bool, args string) {
		t.Helper()
		out.Reset()
		if err := a.Run(t.Context(), strings.Fields(args)); (err == nil) != ok {
			t.Fatalf("%s: %v", args, err)
		}
	}
	run(true, "create --alias w1 --workspace w1 --template modular")
	run(true, "pool register --workspace w1 --capacity 1")
	run(true, "create --alias w2 --workspace k8s-clusters --template modular")
	run(true, "create --alias w3 --workspace w4 --template modular")
	slots, err := a.slots(t.Context())
	if err != nil || len(slots) != 1 || slots[0].Workspace != "w1" {
		t.Fatal(slots, err)
	}
	if sess.Commands[0] != "cd /home/coder && pwd" {
		t.Fatal(sess.Commands)
	}
	if err := os.WriteFile(a.Reg.Path+".repos.json", []byte(`{"console":"git@example.org:group/console.git"}`), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, "pool acquire --task ../oops --repo console")
	run(true, "pool acquire --task work --repo console")
	var result struct{ Alias, Token, Path string }
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Token == "" || result.Alias != "w1" || !strings.HasPrefix(result.Path, "/home/coder/wt/") {
		t.Fatal(out.String(), err)
	}
	run(true, "pool list")
	if strings.Contains(out.String(), result.Token) || strings.Contains(out.String(), "TokenHash") {
		t.Fatal("leaked token")
	}
	run(false, "pool unregister --workspace w1")
	run(false, "pool heartbeat --task work --token bad")
	run(false, "pool release --task work --token bad")
	t.Setenv("PCODE_POOL_TOKEN", result.Token)
	run(true, "pool heartbeat --task work")
	sess.handler = func(string, io.Writer, io.Writer) error {
		// Simulate slow cleanup and verify no cross-conversation lock is held.
		lock, err := os.OpenFile(a.Reg.Path+".pool.json.lock", os.O_RDWR, 0)
		if err != nil {
			t.Error(err)
			return err
		}
		defer lock.Close()
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Errorf("lock held during cleanup: %v", err)
		}
		data, err := os.ReadFile(a.Reg.Path + ".pool.json")
		if err != nil || !strings.Contains(string(data), "releasing") {
			t.Error("release not reserved")
		}
		return fmt.Errorf("dirty")
	}
	run(false, "pool release --task work")
	run(true, "pool heartbeat --task work")
	sess.handler = nil
	run(true, "pool release --task work")
	run(true, "pool acquire --task work --repo console")
	run(false, "pool release --task work")
	run(true, "pool list")
	if !strings.Contains(out.String(), "active") {
		t.Fatal("old token affected new lease")
	}
}

func TestPoolContention(t *testing.T) {
	path := t.TempDir() + "/leases"
	slots := []slot{{"w1", "one", "1", "stopped"}, {"w2", "two", "2", "running"}, {"w3", "three", "3", "running"}}
	results := make(chan error, 16)
	for i := range 16 {
		go func() {
			results <- poolTxn(path, func(s *poolState) error {
				for _, w := range slots {
					s.Members[w.Alias] = w
					s.Capacity[w.ID] = 1
				}
				s.Warm["3"] = "url"
				_, err := s.reserve(slots, lease{Repo: "app", Task: fmt.Sprint(i), Origin: "url"})
				return err
			})
		}()
	}
	wins := 0
	for range 16 {
		if <-results == nil {
			wins++
		}
	}
	if wins != 3 {
		t.Fatal(wins)
	}
	if err := poolTxn(path, func(s *poolState) error {
		for task := range s.Active {
			if _, err := s.reserve(slots, lease{Task: task, Repo: "other", Origin: "other"}); err == nil {
				t.Fatal("duplicate task")
			}
		}
		if _, err := s.reserve(slots, lease{Task: "overflow", Repo: "other", Origin: "other"}); err == nil {
			t.Fatal("oversubscribed")
		}
		s.Active = map[string]lease{}
		for i, want := range []string{"w3", "w2", "w1"} {
			l, e := s.reserve(slots, lease{Task: fmt.Sprint(i), Repo: "app", Origin: "url"})
			if e != nil || l.Alias != want {
				t.Fatal(l, e)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPoolGit(t *testing.T) {
	dir := t.TempDir()
	tree := dir + "/wt/work"
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_AUTHOR_NAME", "Pool")
	t.Setenv("GIT_COMMITTER_NAME", "Pool")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.org")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.org")
	run := func(ok bool, s string) {
		t.Helper()
		cmd := exec.Command("bash", "-ec", s)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); (err == nil) != ok {
			t.Fatalf("%s: %v %s", s, err, out)
		}
	}
	run(true, "git init -b master upstream; cd upstream; git commit --allow-empty -m base")
	l := checkout{Repo: "app", Path: tree, Origin: dir + "/upstream", Branch: "pool/test"}
	git := func(ok, release bool) {
		t.Helper()
		action := "acquire"
		if release {
			action = "release"
		}
		run(ok, strings.ReplaceAll(poolCommand(l, action), "/home/coder", dir))
	}
	git(true, false)
	git(false, false)
	run(true, "echo junk >> repos/app/.git/info/exclude; touch wt/work/junk")
	git(false, true)
	run(true, "rm wt/work/junk")
	run(true, "cd wt/work; touch file")
	git(false, true)
	run(true, "cd wt/work; git add file; git commit -m change")
	git(false, true)
	run(true, "cd wt/work; git push origin HEAD")
	git(true, true)
	git(true, true) // retry after a partial multi-repo cleanup
	run(true, "test ! -e wt/work; cd upstream; echo upstream > version; git add version; git commit -m newer")
	l.Branch = "pool/next"
	git(true, false)
	run(true, "test $(git -C wt/work rev-parse HEAD) = $(git -C upstream rev-parse master)")
	git(true, true)
	run(true, "grep -qx upstream repos/app/version; echo local > repos/app/version; cd upstream; echo newer > version; git commit -am update")
	l.Branch = "pool/dirty-cache"
	git(true, false)
	run(true, "grep -qx local repos/app/version; grep -qx newer wt/work/version")
	git(true, true)
	run(true, "cd repos/app; git commit -am local")
	l.Branch = "pool/diverged-cache"
	git(true, false)
	run(true, "grep -qx local repos/app/version; grep -qx newer wt/work/version")
	git(true, true)
	l.Origin += "-wrong"
	git(false, false)
}

func TestMultiRepo(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "test-conversation")
	sess := &fakeSession{}
	a, out, _ := testApp(t, sess)
	a.Client = poolClient{}
	run := func(ok bool, args string) {
		t.Helper()
		out.Reset()
		if err := a.Run(t.Context(), strings.Fields(args)); (err == nil) != ok {
			t.Fatalf("%s: %v", args, err)
		}
	}
	run(true, "create --alias w1 --workspace w1 --template modular")
	run(true, "pool register --workspace w1 --capacity 1")
	if err := os.WriteFile(a.Reg.Path+".repos.json", []byte(`{"a":"git@g:p/a.git","b":"git@g:p/b.git","c":"git@g:p/c.git","duplicate":"git@g:p/b.git"}`), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, "pool acquire --task work --repo a --repo bad")
	run(false, "pool acquire --task work --repo b --repo duplicate")
	run(true, "pool acquire --task work --repo a --repo b")
	var result struct {
		Token, Alias string
		Worktrees    []checkout
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || len(result.Worktrees) != 2 || result.Token == "" {
		t.Fatal(err)
	}
	run(false, "pool add --task work --repo c --token wrong")
	t.Setenv("PCODE_POOL_TOKEN", result.Token)
	run(false, "pool add --task work --repo duplicate")
	run(true, "pool add --task work --repo c")
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Alias != "w1" || len(result.Worktrees) != 3 || result.Worktrees[2].Repo != "c" || strings.Contains(out.String(), "git@g") {
		t.Fatal(err)
	}
	run(false, "pool acquire --task other --repo a --wait 0")
	calls := 0
	sess.handler = func(cmd string, _, _ io.Writer) error {
		calls++
		if !strings.Contains(cmd, "pool 'check'") {
			t.Errorf("removed before all checks")
		}
		if calls == 3 {
			return fmt.Errorf("dirty")
		}
		return nil
	}
	run(false, "pool release --task work")
	if calls != 3 {
		t.Fatal(calls)
	}
	sess.handler = nil
	run(true, "pool heartbeat --task work")
	run(true, "pool release --task work")
}

func TestPoolOptIn(t *testing.T) {
	a, out, _ := testApp(t, &fakeSession{})
	a.Client = poolClient{}
	run := func(ok bool, args string) {
		t.Helper()
		out.Reset()
		if err := a.Run(t.Context(), strings.Fields(args)); (err == nil) != ok {
			t.Fatalf("%s: %v", args, err)
		}
	}
	run(true, "create --alias clusters --workspace user/k8s-clusters --template modular")
	run(true, "create --alias w1 --workspace w1 --template modular")
	run(true, "create --alias custom --workspace user/build-23 --template modular")
	run(true, "pool list")
	if !strings.Contains(out.String(), `"slots":[]`) {
		t.Fatal(out.String())
	}
	for _, n := range []string{"work-1", "work-1", "custom", "w7", "w8", "w9", "w10", "w11"} {
		run(true, "pool register --workspace "+n)
	}
	slots, err := a.slots(t.Context())
	if err != nil || len(slots) != 7 {
		t.Fatal(slots, err)
	}
	run(true, "pool unregister --workspace custom")
	if _, err := a.Reg.Get("custom"); err != nil {
		t.Fatal(err)
	}
	if err := poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error {
		for _, w := range slots {
			if w.Alias == "custom" {
				if _, e := s.reserve([]slot{w}, lease{Task: "late"}); e == nil {
					t.Fatal("stale reservation")
				}
			}
		}
		m := s.Members["work-1"]
		m.ID = "old"
		s.Members["work-1"] = m
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	run(false, "pool register --workspace work-1")
	run(true, "pool list")
	if !strings.Contains(out.String(), "unavailable") || strings.Contains(out.String(), "clusters") {
		t.Fatal(out.String())
	}
}

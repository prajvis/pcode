// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPoolScheduleResume(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "test-conversation")
	a, out, _ := testApp(t, &fakeSession{})
	a.Client = poolClient{}
	run := func(ok bool, cmd string) string {
		t.Helper()
		out.Reset()
		if err := a.Run(t.Context(), strings.Fields(cmd)); (err == nil) != ok {
			t.Fatalf("%s: %v", cmd, err)
		}
		return out.String()
	}
	for _, w := range []string{"one", "two"} {
		run(true, "pool register --workspace "+w+" --capacity 2")
	}
	for _, r := range []string{"console", "pi-claw", "agent-engine"} {
		run(true, "repo add "+r+" git@g:p/"+r+".git")
	}
	dir := t.TempDir()
	args := func(k string) string { return " --task " + k + " --token-file " + dir + "/" + k }
	acquire := func(task, w, repos string) lease {
		t.Helper()
		var l lease
		b := run(true, "pool acquire --wait 0"+args(task)+" --repo "+strings.ReplaceAll(repos, " ", " --repo "))
		if json.Unmarshal([]byte(b), &l) != nil || l.Alias != w {
			t.Fatal(b)
		}
		return l
	}
	acquire("a", "one", "console pi-claw agent-engine")
	acquire("b", "two", "agent-engine pi-claw")
	c := acquire("c", "two", "console")
	acquire("d", "one", "console pi-claw")
	run(false, "pool register --workspace two --capacity 1")
	run(false, "pool register --workspace two --capacity 0")
	run(false, "pool acquire --repo console --task e --wait 20ms")
	if !strings.Contains(run(true, "pool list"), `"queue":[]`) {
		t.Fatal("ticket leak")
	}
	b := run(true, "pool add"+args("b")+" --repo console")
	if strings.Contains(b, c.Path) || !strings.Contains(b, `"Alias":"two"`) {
		t.Fatal("not isolated")
	}
	if err := poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error {
		l := s.Active["c"]
		l.Heartbeat = time.Now().Add(-4 * time.Hour)
		s.Active["c"] = l
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	run(false, "pool acquire --repo console --task e --wait 0")
	run(true, "pool release"+args("b"))
	run(false, "pool unregister --workspace two")
	run(true, "pool heartbeat"+args("c"))
	if !strings.Contains(run(true, "pool list"), c.Path) {
		t.Fatal("sibling moved")
	}
	acquire("e", "two", "console")
	for _, k := range []string{"a", "c", "d", "e"} {
		run(true, "pool release"+args(k))
	}
}

func TestPoolQueueCancelAndAbandon(t *testing.T) {
	a, _, _ := testApp(t, &fakeSession{})
	a.Client = poolClient{}
	p := a.Reg.Path + ".pool.json"
	if err := a.Reg.Ensure(); err != nil {
		t.Fatal(err)
	}
	f, e := os.OpenFile(p+".first.lock", os.O_RDWR|os.O_CREATE, 0600)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); e != nil {
		t.Fatal(e)
	}
	if e = poolTxn(p, func(s *poolState) error { s.Queue = []string{"dead", "first"}; return nil }); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e = a.admit(ctx, p, "second", []slot{{Alias: "one"}}, time.Hour, func(s *poolState, _ []slot) error {
		if len(s.Queue) != 1 || s.Queue[0] != "first" {
			t.Fatal(s.Queue)
		}
		cancel()
		return errFull
	})
	if !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); e != nil {
		t.Fatal(e)
	}
	if e = poolTxn(p, func(s *poolState) error {
		if strings.Join(s.Queue, ",") != "first" {
			t.Fatal(s.Queue)
		}
		if err := s.pruneQueue(p); err != nil {
			return err
		}
		if len(s.Queue) != 0 {
			t.Fatal(s.Queue)
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}

func TestPoolParallelClone(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	run := func(cmd string) error {
		c := exec.Command("bash", "-ec", cmd)
		c.Dir = dir
		if b, e := c.CombinedOutput(); e != nil {
			return fmt.Errorf("%w: %s", e, b)
		}
		return nil
	}
	if e := run("git init -b main src; cd src; git -c user.name=Test -c user.email=test@example.org commit --allow-empty -m init"); e != nil {
		t.Fatal(e)
	}
	parallel := func(action string) {
		t.Helper()
		done := make(chan error, 3)
		for _, k := range []string{"a", "b", "c"} {
			go func() {
				w := checkout{Repo: "app", Origin: dir + "/src", Path: dir + "/wt/" + k, Branch: "pool/" + k}
				done <- run(strings.ReplaceAll(poolCommand(w, action), "/home/coder", dir))
			}()
		}
		for range 3 {
			if e := <-done; e != nil {
				t.Error(e)
			}
		}
	}
	parallel("acquire")
	if e := run("test $(git -C repos/app worktree list | wc -l) = 4"); e != nil {
		t.Fatal(e)
	}
	parallel("release")
	if e := run("test $(git -C repos/app worktree list | wc -l) = 1"); e != nil {
		t.Fatal(e)
	}
}

func TestPoolSharedContention(t *testing.T) {
	path := t.TempDir() + "/shared"
	slots := []slot{{"a", "a", "1", "running"}, {"b", "b", "2", "running"}}
	done := make(chan error, 24)
	for i := range 24 {
		go func() {
			done <- poolTxn(path, func(s *poolState) error {
				for _, w := range slots {
					s.Members[w.Alias] = w
				}
				_, err := s.reserve(slots, lease{Task: fmt.Sprint(i), Origin: "same"})
				return err
			})
		}()
	}
	wins := 0
	for range 24 {
		if e := <-done; e == nil {
			wins++
		} else if !errors.Is(e, errFull) {
			t.Error(e)
		}
	}
	if wins != 6 {
		t.Fatal(wins)
	}
	if err := poolTxn(path, func(s *poolState) error {
		for _, w := range slots {
			if s.view(w).Tasks != 3 {
				t.Fatal(w)
			}
		}
		return poolReadOnly
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPoolConversationOwnership(t *testing.T) {
	a, out, _ := testApp(t, &fakeSession{})
	a.Client = poolClient{}
	run := func(ok bool, cmd string) string {
		t.Helper()
		out.Reset()
		if err := a.Run(t.Context(), strings.Fields(cmd)); (err == nil) != ok {
			t.Fatalf("%s: %v", cmd, err)
		}
		return out.String()
	}
	t.Setenv("CONVERSATION_ID", "")
	run(true, "pool register --workspace one")
	run(true, "pool list")
	for _, r := range []string{"a", "b"} {
		run(true, "repo add "+r+" git@g:p/"+r+".git")
	}
	opts := " --task job --token-file " + t.TempDir() + "/lease"
	acquire := "pool acquire --repo a" + opts
	run(false, acquire)
	run(false, acquire+" --conversation-id -invalid")
	fallback := " --conversation-id client:42"
	if !strings.Contains(run(true, acquire+fallback), `"ConversationID":"client:42"`) {
		t.Fatal("missing fallback")
	}
	run(false, "pool heartbeat"+opts)
	run(false, "pool release"+opts+" --conversation-id wrong")
	run(true, "pool heartbeat"+opts+fallback)
	run(true, "pool release"+opts+fallback)
	opts = " --task next --token-file " + t.TempDir() + "/lease"
	t.Setenv("CONVERSATION_ID", "real-owner")
	run(true, "pool acquire --repo a"+opts+fallback)
	if !strings.Contains(run(true, "pool list"), `"ConversationID":"real-owner"`) {
		t.Fatal("override won")
	}
	t.Setenv("CONVERSATION_ID", "stranger")
	for _, op := range []string{"add --repo b", "heartbeat", "release"} {
		run(false, "pool "+op+opts+" --conversation-id real-owner")
	}
	t.Setenv("CONVERSATION_ID", "real-owner")
	run(true, "pool add --repo b"+opts+fallback)
	run(true, "pool heartbeat"+opts)
	run(true, "pool release"+opts+fallback)
}

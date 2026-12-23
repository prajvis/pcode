// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prajvis/pcode/pcode/internal/registry"
)

func TestManagedLifecycle(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "owner-1")
	sess := &fakeSession{}
	a, out, _ := testApp(t, sess)
	a.Client = poolClient{}
	run := func(ok bool, args ...string) string {
		t.Helper()
		out.Reset()
		err := a.Run(t.Context(), args)
		if (err == nil) != ok {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}
	run(true, "pool", "register", "--workspace", "one", "--capacity", "4")
	run(true, "pool", "register", "--workspace", "two", "--capacity", "4")
	run(true, "repo", "add", "console", "git@g:p/console.git")
	run(true, "repo", "add", "pi-claw", "git@g:p/pi-claw.git")

	got := run(true, "pool", "acquire", "--wait", "0", "--repo", "console:be", "--repo", "console:fe", "--repo", "pi-claw:pc")
	if strings.Contains(got, "Token") || strings.Contains(got, `"Token"`) {
		t.Fatal("printed token", got)
	}
	var l lease
	if err := json.Unmarshal([]byte(got), &l); err != nil || !l.Managed || l.Task == "" || len(l.Worktrees) != 3 {
		t.Fatal(got, err)
	}
	if l.Worktrees[0].Alias != "be" || l.Worktrees[1].Alias != "fe" || l.Worktrees[2].Alias != "pc" {
		t.Fatal(l.Worktrees)
	}
	if l.ID == "" {
		t.Fatal("same origin trees must share a worker", l.Worktrees)
	}
	if l.Worktrees[0].Base != l.Worktrees[1].Base {
		t.Fatal("same origin base", l.Worktrees)
	}
	data, err := os.ReadFile(a.Reg.Path + ".pool.json")
	if err != nil || strings.Contains(string(data), "TokenHash") {
		t.Fatal("token in managed state", err)
	}
	if _, e := os.Stat(filepath.Join(filepath.Dir(a.Reg.Path), "pool-credentials")); !os.IsNotExist(e) {
		t.Fatal("unexpected credentials")
	}
	run(true, "pool", "recover", "--task", l.Task)
	listed := run(true, "list")
	if !strings.Contains(listed, "be") || !strings.Contains(listed, "fe") || !strings.Contains(listed, "pc") {
		t.Fatal(listed)
	}
	run(true, "be", "exec", "pwd")
	joined := strings.Join(sess.Commands, "\n")
	if !strings.Contains(joined, l.Worktrees[0].Path) {
		t.Fatal(joined)
	}
	before := time.Now().UTC().Add(-time.Minute)
	if err := poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error {
		cur := s.Active[l.Task]
		cur.Heartbeat = before
		s.Active[l.Task] = cur
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	run(true, "fe", "threads")
	var hb time.Time
	if err := poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error {
		hb = s.Active[l.Task].Heartbeat
		return poolReadOnly
	}); err != nil || !hb.After(before) {
		t.Fatal(hb, err)
	}

	run(true, "pool", "add", "be", "--repo", "pi-claw:extra")
	run(true, "extra", "exec", "pwd")
	run(false, "pool", "acquire", "--wait", "0", "--repo", "console:be")
	run(false, "pool", "acquire", "--wait", "0", "--repo", "console:website")

	run(true, "pool", "grant", "be", "child-9")
	t.Setenv("CONVERSATION_ID", "child-9")
	run(true, "be", "exec", "pwd")
	run(false, "pool", "release", "be")
	run(false, "pool", "add", "be", "--repo", "console:zz")
	run(false, "pool", "heartbeat", "be")
	t.Setenv("CONVERSATION_ID", "owner-1")
	run(true, "pool", "revoke", "be", "child-9")
	t.Setenv("CONVERSATION_ID", "child-9")
	run(false, "be", "exec", "pwd")
	t.Setenv("CONVERSATION_ID", "owner-1")

	run(true, "pool", "release", "fe")
	run(true, "be", "exec", "pwd")
	run(false, "fe", "exec", "pwd")
	run(true, "pool", "release", "--all")
	run(false, "be", "exec", "pwd")
	run(true, "pool", "acquire", "--wait", "0", "--repo", "console")
	run(true, "console", "exec", "pwd")
	run(true, "pool", "release", "console")
}

func TestManagedAffinityCapacityAndImpossible(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "owner-aff")
	a, out, _ := testApp(t, &fakeSession{})
	a.Client = poolClient{}
	run := func(ok bool, args ...string) string {
		t.Helper()
		out.Reset()
		err := a.Run(t.Context(), args)
		if (err == nil) != ok {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}
	run(true, "pool", "register", "--workspace", "one", "--capacity", "2")
	run(true, "pool", "register", "--workspace", "two", "--capacity", "2")
	run(true, "repo", "add", "console", "git@g:p/console.git")
	run(true, "repo", "add", "pi-claw", "git@g:p/pi-claw.git")
	run(true, "repo", "add", "other", "git@g:p/other.git")

	var first lease
	if err := json.Unmarshal([]byte(run(true, "pool", "acquire", "--wait", "0", "--repo", "console:be")), &first); err != nil {
		t.Fatal(err)
	}
	var second lease
	if err := json.Unmarshal([]byte(run(true, "pool", "acquire", "--wait", "0", "--repo", "other:ot")), &second); err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID {
		t.Fatal("owner affinity lost", first.Worktrees, second.Worktrees)
	}
	run(false, "pool", "acquire", "--wait", "0", "--repo", "console:x", "--repo", "pi-claw:y", "--repo", "other:z")
	run(true, "pool", "release", "--all")

	run(true, "pool", "register", "--workspace", "one", "--capacity", "1")
	run(true, "pool", "unregister", "--workspace", "two")
	err := a.Run(t.Context(), []string{"pool", "acquire", "--wait", "0", "--repo", "console:be", "--repo", "pi-claw:pc"})
	if err == nil || !strings.Contains(err.Error(), "impossible") {
		t.Fatal(err)
	}
}

func TestManagedBypassInfraAndLegacyGuard(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "owner-guard")
	sess := &fakeSession{}
	a, out, _ := testApp(t, sess)
	a.Client = poolClient{}
	run := func(ok bool, args ...string) string {
		t.Helper()
		out.Reset()
		err := a.Run(t.Context(), args)
		if (err == nil) != ok {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}
	run(true, "pool", "register", "--workspace", "one")
	if err := a.Reg.Upsert(registry.Record{Alias: "side", Workspace: "one", Repo: "/home/coder/side", AICLI: "cursor"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Reg.Upsert(registry.Record{Alias: "infra", Workspace: "prajvis/infra/box", Repo: "/home/coder/infra", AICLI: "cursor"}); err != nil {
		t.Fatal(err)
	}
	run(false, "one", "exec", "pwd")
	run(false, "side", "exec", "pwd")
	run(true, "infra", "exec", "pwd")
	run(false, "pool", "register", "--workspace", "infra")
	run(true, "repo", "add", "console", "git@g:p/console.git")
	tokenFile := filepath.Join(t.TempDir(), "legacy")
	run(true, "pool", "acquire", "--task", "legacy", "--repo", "console", "--token-file", tokenFile)
	run(false, "pool", "release", "legacy")
	run(true, "pool", "heartbeat", "--task", "legacy", "--token-file", tokenFile)
	run(true, "pool", "release", "--task", "legacy", "--token-file", tokenFile)
}

func TestManagedLegacyTokenFile(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "owner-legacy")
	a, out, _ := testApp(t, &fakeSession{})
	a.Client = poolClient{}
	run := func(ok bool, args ...string) string {
		t.Helper()
		out.Reset()
		err := a.Run(t.Context(), args)
		if (err == nil) != ok {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}
	run(true, "pool", "register", "--workspace", "one")
	run(true, "repo", "add", "console", "git@g:p/console.git")
	token := filepath.Join(t.TempDir(), "lease")
	run(true, "pool", "acquire", "--task", "legacy", "--repo", "console", "--token-file", token)
	run(false, "pool", "release", "legacy")
	run(true, "pool", "heartbeat", "--task", "legacy", "--token-file", token)
	run(true, "pool", "release", "--task", "legacy", "--token-file", token)

	run(true, "pool", "acquire", "--wait", "0", "--repo", "console:be")
	var task string
	if err := poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error {
		for k := range s.Active {
			task = k
		}
		return poolReadOnly
	}); err != nil {
		t.Fatal(err)
	}
	run(false, "pool", "heartbeat", "--task", task, "--token", "nope")
	run(false, "pool", "release", "--task", task, "--token", "nope")
	run(true, "pool", "recover", "--task", task)
	run(true, "pool", "release", "be")
}

func TestManagedReleaseFailureKeepsLease(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "owner-fail")
	sess := &fakeSession{}
	a, out, _ := testApp(t, sess)
	a.Client = poolClient{}
	run := func(ok bool, args ...string) string {
		t.Helper()
		out.Reset()
		err := a.Run(t.Context(), args)
		if (err == nil) != ok {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}
	run(true, "pool", "register", "--workspace", "one")
	run(true, "repo", "add", "console", "git@g:p/console.git")
	run(true, "pool", "acquire", "--wait", "0", "--repo", "console:be", "--repo", "console:fe")
	sess.handler = func(string, io.Writer, io.Writer) error { return fmt.Errorf("dirty") }
	run(false, "pool", "release", "be")
	sess.handler = nil
	run(true, "be", "exec", "pwd")
	run(true, "pool", "heartbeat", "be")
	run(true, "pool", "release", "--all")
}

func TestManagedUseSerializesRelease(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "owner-lock")
	started := make(chan struct{})
	release := make(chan struct{})
	sess := &fakeSession{handler: func(cmd string, _, _ io.Writer) error {
		if strings.Contains(cmd, "sleep-lock") {
			close(started)
			<-release
		}
		return nil
	}}
	a, _, _ := testApp(t, sess)
	a.Client = poolClient{}
	if err := a.Run(t.Context(), []string{"pool", "register", "--workspace", "one"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Run(t.Context(), []string{"repo", "add", "console", "git@g:p/console.git"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Run(t.Context(), []string{"pool", "acquire", "--wait", "0", "--repo", "console:be"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- a.Run(context.Background(), []string{"be", "exec", "sleep-lock"})
	}()
	<-started
	released := make(chan error, 1)
	go func() {
		released <- a.Run(context.Background(), []string{"pool", "release", "be"})
	}()
	select {
	case err := <-released:
		t.Fatal("release overtook use", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-released; err != nil {
		t.Fatal(err)
	}
}

func TestManagedAcquireRace(t *testing.T) {
	a, _, _ := testApp(t, &fakeSession{})
	a.Client = poolClient{}
	if err := a.Run(t.Context(), []string{"pool", "register", "--workspace", "one", "--capacity", "2"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Run(t.Context(), []string{"repo", "add", "console", "git@g:p/console.git"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	t.Setenv("CONVERSATION_ID", "")
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := *a
			local.Stdout = io.Discard
			local.Stderr = io.Discard
			errs <- local.Run(context.Background(), []string{"pool", "acquire", "--wait", "0", "--conversation-id", fmt.Sprintf("racer-%d", i), "--repo", fmt.Sprintf("console:a%d", i)})
		}()
	}
	wg.Wait()
	close(errs)
	wins := 0
	for err := range errs {
		if err == nil {
			wins++
		}
	}
	if wins != 2 {
		t.Fatal(wins)
	}
}

func TestManagedConversationWinsAndAINamespace(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "")
	sess := &fakeSession{handler: func(command string, stdout, stderr io.Writer) error {
		if strings.Contains(command, "create-chat") {
			fmt.Fprintln(stdout, "11111111-2222-3333-4444-555555555555")
			return nil
		}
		if strings.Contains(command, "agent") {
			fmt.Fprintln(stdout, `{"type":"result","result":"ok"}`)
		}
		return nil
	}}
	a, out, _ := testApp(t, sess)
	a.Client = poolClient{}
	run := func(ok bool, args ...string) string {
		t.Helper()
		out.Reset()
		err := a.Run(t.Context(), args)
		if (err == nil) != ok {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}
	run(true, "pool", "register", "--workspace", "one")
	run(true, "repo", "add", "console", "git@g:p/console.git")
	run(false, "pool", "acquire", "--wait", "0", "--repo", "console:be")
	run(true, "pool", "acquire", "--wait", "0", "--repo", "console:be", "--conversation-id", "flag-owner")
	t.Setenv("CONVERSATION_ID", "env-owner")
	run(false, "be", "exec", "pwd")
	t.Setenv("CONVERSATION_ID", "flag-owner")
	run(true, "be", "ai", "review", "hello")
	rec, e := a.lookup("be")
	if e != nil {
		t.Fatal(e)
	}
	key := rec.Alias
	if _, err := a.Threads.Read(key, "review"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Threads.Read("be", "review"); err == nil {
		t.Fatal("shared AI namespace")
	}
	run(true, "be", "stop", "review")
	run(true, "pool", "release", "be")
}

func TestManagedPutGet(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "owner-files")
	payload := "hello-managed"
	sess := &fakeSession{handler: func(command string, stdout, stderr io.Writer) error {
		if strings.Contains(command, "sha256sum") && strings.Contains(command, "cat >") {
			return nil
		}
		if strings.Contains(command, "sha256sum") {
			fmt.Fprintln(stdout, sumOf(payload))
			return nil
		}
		if strings.Contains(command, "cat --") {
			fmt.Fprint(stdout, payload)
		}
		return nil
	}}
	a, _, _ := testApp(t, sess)
	a.Client = poolClient{}
	if err := a.Run(t.Context(), []string{"pool", "register", "--workspace", "one"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Run(t.Context(), []string{"repo", "add", "console", "git@g:p/console.git"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Run(t.Context(), []string{"pool", "acquire", "--wait", "0", "--repo", "console:be"}); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(src, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.Run(t.Context(), []string{"be", "put", src, "note.txt"}); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out.txt")
	if err := a.Run(t.Context(), []string{"be", "get", "note.txt", dst}); err != nil {
		t.Fatal(err)
	}
	if err := a.Run(t.Context(), []string{"pool", "release", "be"}); err != nil {
		t.Fatal(err)
	}
}

func TestPoolRejectsSquashByMessage(t *testing.T) {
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
	run(true, "git init -b main upstream; cd upstream; git commit --allow-empty -m base")
	l := checkout{Repo: "app", Path: tree, Origin: dir + "/upstream", Branch: "pool/test"}
	run(true, strings.ReplaceAll(poolCommand(l, "acquire"), "/home/coder", dir))
	run(true, "cd wt/work; echo change > file; git add file; git commit -m 'same message'")
	run(true, "cd upstream; echo other > other; git add other; git commit -m other; git fetch "+dir+"/repos/app pool/test; git merge --squash FETCH_HEAD; git commit -m 'same message'")
	run(false, strings.ReplaceAll(poolCommand(l, "release"), "/home/coder", dir))
	run(true, "cd wt/work; git push origin HEAD")
	run(true, strings.ReplaceAll(poolCommand(l, "release"), "/home/coder", dir))
}

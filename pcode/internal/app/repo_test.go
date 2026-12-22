// SPDX-License-Identifier: Apache-2.0

package app

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

func TestRepoLifecycle(t *testing.T) {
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
	run(true, "pool register --workspace w1")
	run(true, "repo list")
	if out.String() != "{}\n" {
		t.Fatal(out)
	}
	for range 2 {
		run(true, "repo add a git@g:p/a.git")
	}
	for _, arg := range []string{"a git@g:p/x.git", "x git@g:p/a.git", "clusters git@g:p/c.git", "c git@g:p/clusters.git", "x https://g/x.git", "x git@g:../x.git"} {
		run(false, "repo add "+arg)
	}
	run(true, "repo show a")
	if out.String() != "git@g:p/a.git\n" {
		t.Fatal(out)
	}
	run(true, "repo add b git@g:p/b.git")
	f := t.TempDir() + "/token"
	opts := " --task job --token-file " + f
	if err := os.WriteFile(f, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, "pool acquire --repo a"+opts)
	if b, _ := os.ReadFile(f); string(b) != "keep" {
		t.Fatal("overwrite")
	}
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	run(true, "pool acquire --repo a"+opts)
	b, err := os.ReadFile(f)
	if err != nil || len(b) < 2 || strings.Contains(out.String(), strings.TrimSpace(string(b))) {
		t.Fatal("token handling")
	}
	if st, e := os.Stat(f); e != nil || st.Mode().Perm() != 0600 {
		t.Fatal("mode")
	}
	run(true, "pool add --repo b"+opts)
	run(false, "repo remove a")
	run(false, "repo remove b")
	run(true, "pool heartbeat"+opts)
	run(true, "pool release"+opts)
	run(true, "repo remove a")
	run(false, "repo show a")
	p := a.Reg.Path + ".repos.json"
	if err := os.WriteFile(p, []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	run(false, "repo add c git@g:p/c.git")
	if b, _ := os.ReadFile(p); string(b) != "null" {
		t.Fatal("malformed registry overwritten")
	}
}
func TestRepoConcurrent(t *testing.T) {
	a, _, _ := testApp(t, &fakeSession{})
	a.Stdout = io.Discard
	if err := a.Reg.Ensure(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 8)
	for i := range 8 {
		go func() { done <- a.repo([]string{"add", fmt.Sprintf("a%d", i), fmt.Sprintf("git@g:p/a%d.git", i)}) }()
	}
	for range 8 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if m, e := readRepos(a.Reg.Path + ".repos.json"); e != nil || len(m) != 8 {
		t.Fatal(m, e)
	}
}

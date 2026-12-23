// SPDX-License-Identifier: Apache-2.0
package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestReferences(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "reader")
	sess := &fakeSession{}
	a, out, _ := testApp(t, sess)
	a.Client = poolClient{}
	run := func(ok bool, line string) string {
		t.Helper()
		out.Reset()
		if e := a.Run(t.Context(), strings.Fields(line)); (e == nil) != ok {
			t.Fatalf("%s: %v", line, e)
		}
		return out.String()
	}
	run(true, "pool register --workspace one --capacity 4")
	run(true, "repo add console git@g:p/console.git")
	run(true, "repo add claw git@g:p/claw.git")
	run(false, "clone file:///tmp/foo ref")
	run(false, "clone https://github.com/x/../y ref")
	run(true, "clone https://github.com/org/example.git ref")
	run(false, "ref exec pwd")
	run(true, "ref read pwd")
	run(false, "pool acquire --repo console:ref")
	run(true, "console read --ref main ls")
	run(false, "console read --ref -oops ls")
	run(false, "ref put - x")
	run(false, "pool unregister --workspace one")
	t.Setenv("CONVERSATION_ID", "other")
	run(false, "ref read pwd")
	t.Setenv("CONVERSATION_ID", "reader")
	run(true, "remove ref")
	run(false, "ref read pwd")
	var l lease
	if e := json.Unmarshal([]byte(run(true, "pool acquire --wait 0 --repo console:be --repo console:fe --repo console:perm --repo claw:pc")), &l); e != nil || len(l.Worktrees) != 4 || !validPin(l.Worktrees[0].Pin) {
		t.Fatal(e, l)
	}
	run(true, "be read ls")
	run(true, "pool doctor --json")
	run(true, "pool release be fe")
	run(true, "pool release --all")
	for _, cmd := range sess.Commands {
		if e := exec.Command("bash", "-n", "-c", cmd).Run(); e != nil {
			t.Fatal(e)
		}
	}
}
func TestPinnedCheckouts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	run := func(s string) string {
		t.Helper()
		cmd := exec.Command("bash", "-ec", strings.ReplaceAll(s, "/home/coder", dir))
		cmd.Dir = dir
		cmd.Stderr = os.Stderr
		b, e := cmd.Output()
		if e != nil {
			t.Fatal(e)
		}
		return strings.TrimSpace(string(b))
	}
	run("git init -q -b main src;cd src;git config user.name pool;git config user.email pool@example.org;git commit -q --allow-empty -m first")
	c := checkout{Repo: "demo", Origin: dir + "/src", Branch: "pool/one", Path: dir + "/wt/one"}
	sha := run(poolCommand(c, "acquire"))
	if !validPin(sha) {
		t.Fatal(sha)
	}
	run("cd src;git commit -q --allow-empty -m second")
	d := c
	d.Pin = sha
	d.Path = dir + "/wt/two"
	d.Branch = "pool/two"
	if run(poolCommand(d, "acquire")) != sha {
		t.Fatal("pin changed")
	}
	run(poolCommand(c, "release"))
	run(poolCommand(d, "release"))
}

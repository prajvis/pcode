// SPDX-License-Identifier: Apache-2.0
package app

import (
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestPoolRecover(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "test-conversation")
	for _, phase := range []string{"preparing", "active", "releasing"} {
		t.Run(phase, func(t *testing.T) {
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
			run(true, "repo add a git@g:p/a.git")
			for _, v := range []string{"b=main", "a=../x", "a=-x", "a=refs//x", "a=main --base a=other"} {
				run(false, "pool acquire --task job --repo a --base "+v)
			}
			run(true, "pool acquire --task job --repo a --base a=release/test")
			if !strings.Contains(out.String(), "release/test") {
				t.Fatal("missing override")
			}
			run(false, "pool release --task job --clean ../dist")
			preview := func() string {
				run(true, "pool recover --task job")
				var r struct{ Fingerprint string }
				if json.Unmarshal(out.Bytes(), &r) != nil || r.Fingerprint == "" || strings.Contains(out.String(), "TokenHash") {
					t.Fatal("bad preview")
				}
				return r.Fingerprint
			}
			cmd := "pool recover --task job --writers-stopped --confirm "
			f := preview()
			run(false, cmd+f+" --force --owner-approved")
			p := a.Reg.Path + ".pool.json"
			if err := poolTxn(p, func(s *poolState) error {
				l := s.Active["job"]
				l.Heartbeat = time.Now().UTC()
				l.Phase = phase
				s.Active["job"] = l
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			run(false, cmd+f)
			f = preview()
			t.Setenv("CONVERSATION_ID", "other")
			run(false, cmd+f+" --conversation-id test-conversation")
			t.Setenv("CONVERSATION_ID", "test-conversation")
			run(false, "pool recover --task job --confirm "+f)
			sess.handler = func(string, io.Writer, io.Writer) error { return errors.New("dirty") }
			run(false, cmd+f)
			if preview() != f {
				t.Fatal("lost lease")
			}
			sess.handler = func(string, io.Writer, io.Writer) error {
				if a.Run(t.Context(), strings.Fields(cmd+f)) == nil {
					t.Fatal("concurrent recovery allowed")
				}
				return nil
			}
			run(true, cmd+f)
			run(false, cmd+f)
		})
	}
}

func TestPoolArtifactsAndBase(t *testing.T) {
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

	git := func(ok bool, action, clean string, prep bool) {
		t.Helper()
		run(ok, strings.ReplaceAll(gitCommand(l, action, clean, prep), "/home/coder", dir))
	}
	git(true, "check", "", true)
	run(true, "cd upstream; git branch alternate; echo main > version; git add version; git commit -m main")
	git(true, "acquire", "", false)
	run(true, "grep -qx main wt/work/version; echo node_modules/ >> repos/app/.git/info/exclude; mkdir wt/work/node_modules; touch wt/work/node_modules/file")
	git(false, "release", "", false)
	git(true, "check", "node_modules", false)
	run(true, "test -f wt/work/node_modules/file; touch wt/work/junk")
	git(false, "release", "node_modules", false)
	run(true, "test -f wt/work/node_modules/file; rm wt/work/junk; touch wt/work/node_modules/.env")
	git(false, "release", "node_modules", false)
	run(true, "rm wt/work/node_modules/.env; ln -s ../../upstream wt/work/dist")
	git(false, "release", "node_modules,dist", false)
	run(true, "rm wt/work/dist; mkdir wt/work/build; touch wt/work/build/file")
	git(false, "release", "node_modules,build", false)
	run(true, "rm wt/work/build/file; rmdir wt/work/build; git -C wt/work add -f node_modules/file")
	git(false, "release", "node_modules", false)
	run(true, "git -C wt/work restore --staged node_modules/file")
	git(true, "release", "node_modules", false)
	run(true, "test ! -e wt/work")
	l.Base = "alternate"
	l.Branch = "pool/alternate"
	git(true, "acquire", "", false)
	run(true, "test ! -e wt/work/version")
	git(true, "release", "", false)
	l.Branch = "pool/never-started"
	git(true, "release", "", true)
	git(false, "release", "", false)
}

func TestPoolRecoverManagedInterruptedAdd(t *testing.T) {
	t.Setenv("CONVERSATION_ID", "parent")
	sess := &fakeSession{}
	a, out, _ := testApp(t, sess)
	a.Client = poolClient{}
	run := func(ok bool, cmd string) string {
		t.Helper()
		out.Reset()
		err := a.Run(t.Context(), strings.Fields(cmd))
		if (err == nil) != ok {
			t.Fatalf("%s: %v", cmd, err)
		}
		return out.String()
	}
	run(true, "pool register --workspace one")
	run(true, "repo add app git@g:p/app.git")
	var l lease
	if err := json.Unmarshal([]byte(run(true, "pool acquire --repo app:keep --wait 120")), &l); err != nil {
		t.Fatal(err)
	}
	fail := func(string, io.Writer, io.Writer) error { return errors.New("setup interrupted") }
	sess.handler = fail
	run(false, "pool add keep --repo app:extra")
	sess.handler = nil
	cmd := "pool recover --task " + l.Task
	if !strings.Contains(run(true, cmd), `"minimumIdle":"0s"`) {
		t.Fatal("unexpected delay")
	}
	start := len(sess.Commands)
	run(true, cmd+" --writers-stopped")
	for _, s := range sess.Commands[start:] {
		if strings.Contains(s, l.Path) {
			t.Fatal("original tree touched")
		}
	}
	run(true, "keep exec pwd")
	run(false, "extra exec pwd")
	sess.handler = fail
	run(false, cmd+" --writers-stopped")
	var preview struct {
		Fingerprint   string
		ForceEligible bool
	}
	if json.Unmarshal([]byte(run(true, cmd)), &preview) != nil || !preview.ForceEligible {
		t.Fatal("missing failure receipt")
	}
	force := cmd + " --writers-stopped --force --confirm " + preview.Fingerprint
	run(false, force)
	run(false, force+" --owner-approved=false")
	t.Setenv("CONVERSATION_ID", "child")
	run(false, force+" --owner-approved")
	t.Setenv("CONVERSATION_ID", "parent")
	run(true, "pool heartbeat keep")
	run(false, force+" --owner-approved")
	run(false, cmd+" --writers-stopped")
	if json.Unmarshal([]byte(run(true, cmd)), &preview) != nil {
		t.Fatal("preview")
	}
	n := len(sess.Commands)
	run(true, cmd+" --force --owner-approved --writers-stopped --confirm "+preview.Fingerprint)
	if len(sess.Commands) != n {
		t.Fatal("force touched remote")
	}
	run(false, cmd)
	sess.handler = nil
	run(true, "pool acquire --repo app:keep")
	run(true, "pool release keep")
}
func TestPoolWaitUnits(t *testing.T) {
	for arg, want := range map[string]time.Duration{"": 30 * time.Second, "120": 2 * time.Minute, "2m": 2 * time.Minute, "0": 0, "200ms": 200 * time.Millisecond, "-1": -1, "oops": -1, "18446744073709551615": -1} {
		var args []string
		if arg != "" {
			args = []string{"--wait", arg}
		}
		_, _, d, _, _, _, _, err := parseManagedFlags(args, true)
		if (err != nil) != (want < 0) || err == nil && d != want {
			t.Errorf("%q: %s %v", arg, d, err)
		}
	}
}

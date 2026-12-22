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
			run(false, cmd+f)
			p := a.Reg.Path + ".pool.json"
			if err := poolTxn(p, func(s *poolState) error {
				l := s.Active["job"]
				l.Heartbeat = time.Now().Add(-time.Hour)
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

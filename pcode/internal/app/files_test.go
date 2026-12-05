// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prajvis/pcode/pcode/internal/execx"
)

func sumOf(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func TestExecForwardsStdin(t *testing.T) {
	sess := &fakeSession{}
	app, _, _ := testApp(t, sess)
	app.Stdin = strings.NewReader("line one\nline two\n")
	if err := app.Run(context.Background(), []string{"website", "exec", "cat > notes.txt"}); err != nil {
		t.Fatal(err)
	}
	if len(sess.Stdins) != 1 || sess.Stdins[0] != "line one\nline two\n" {
		t.Fatalf("stdin not forwarded: %q", sess.Stdins)
	}
}

// cursorHandler answers create-chat and the agent run with a result event.
func cursorHandler(command string, stdout, stderr io.Writer) error {
	if strings.Contains(command, "create-chat") {
		fmt.Fprintln(stdout, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")
		return nil
	}
	if strings.Contains(command, "setsid") {
		fmt.Fprintln(stdout, `{"type":"result","result":"ok"}`)
	}
	return nil
}

func TestAIPromptTravelsAsFileNotCommandLine(t *testing.T) {
	sess := &fakeSession{handler: cursorHandler}
	app, _, _ := testApp(t, sess)
	prompt := "don't touch the user's `config`; run \"$(make test)\""
	if err := app.Run(context.Background(), []string{"website", "ai", "feat", prompt}); err != nil {
		t.Fatal(err)
	}
	if len(sess.Stdins) != 1 || sess.Stdins[0] != prompt {
		t.Fatalf("prompt upload got %q", sess.Stdins)
	}
	var run string
	for _, c := range sess.Commands {
		if strings.Contains(c, "setsid") {
			run = c
		}
		if strings.Contains(c, "make test") || strings.Contains(c, "config`") {
			t.Fatalf("prompt text leaked into a command line: %s", c)
		}
	}
	if !strings.Contains(run, "pcode_prompt") || !strings.Contains(run, ".pcode/prompts/website-feat-") {
		t.Fatalf("run does not read the prompt file: %s", run)
	}
}

func TestAIPromptFileFromStdin(t *testing.T) {
	sess := &fakeSession{handler: cursorHandler}
	app, _, _ := testApp(t, sess)
	app.Stdin = strings.NewReader("brief from stdin\n")
	if err := app.Run(context.Background(), []string{"website", "ai", "--prompt-file", "-", "feat"}); err != nil {
		t.Fatal(err)
	}
	if len(sess.Stdins) != 1 || sess.Stdins[0] != "brief from stdin\n" {
		t.Fatalf("prompt upload got %q", sess.Stdins)
	}
}

func TestAIRejectsEmptyPromptFileBeforeDialing(t *testing.T) {
	sess := &fakeSession{handler: cursorHandler}
	app, _, _ := testApp(t, sess)
	empty := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(empty, []byte("  \n\t\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := app.Run(context.Background(), []string{"website", "ai", "--prompt-file", empty, "feat"})
	if err == nil || !strings.Contains(err.Error(), "prompt is empty") {
		t.Fatalf("err=%v", err)
	}
	if len(sess.Commands) != 0 {
		t.Fatalf("nothing should run for an empty prompt: %q", sess.Commands)
	}
}

func TestAIRejectsOversizedPrompt(t *testing.T) {
	sess := &fakeSession{handler: cursorHandler}
	app, _, _ := testApp(t, sess)
	err := app.Run(context.Background(), []string{"website", "ai", "feat", strings.Repeat("x", execx.MaxArgBytes+1)})
	if err == nil || !strings.Contains(err.Error(), "one argument") {
		t.Fatalf("err=%v", err)
	}
	if len(sess.Commands) != 0 {
		t.Fatalf("nothing should run for an oversized prompt: %d commands", len(sess.Commands))
	}
}

func TestPutSendsFileAndChecksum(t *testing.T) {
	sess := &fakeSession{}
	app, _, stderr := testApp(t, sess)
	local := filepath.Join(t.TempDir(), "fix.patch")
	body := "diff --git a/x b/x\n+it's here\n"
	if err := os.WriteFile(local, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.Run(context.Background(), []string{"website", "put", local, "tmp/fix.patch"}); err != nil {
		t.Fatal(err)
	}
	if len(sess.Stdins) != 1 || sess.Stdins[0] != body {
		t.Fatalf("put body %q", sess.Stdins)
	}
	if !strings.Contains(sess.Commands[0], sumOf(body)) || !strings.Contains(sess.Commands[0], "cd '/home/coder/website'") {
		t.Fatalf("put command: %s", sess.Commands[0])
	}
	if !strings.Contains(stderr.String(), fmt.Sprintf("put %d bytes -> tmp/fix.patch", len(body))) {
		t.Fatalf("stderr: %s", stderr.String())
	}
}

func TestGetWritesVerifiedFile(t *testing.T) {
	body := "coverage: 91%\n"
	sess := &fakeSession{handler: func(command string, stdout, stderr io.Writer) error {
		if strings.Contains(command, "sha256sum") {
			fmt.Fprintln(stdout, sumOf(body))
			return nil
		}
		if strings.Contains(command, "cat -- ") {
			fmt.Fprint(stdout, body)
		}
		return nil
	}}
	app, _, _ := testApp(t, sess)
	local := filepath.Join(t.TempDir(), "out", "coverage.txt")
	if err := app.Run(context.Background(), []string{"website", "get", "coverage.txt", local}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(local)
	if err != nil || string(got) != body {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestGetMismatchLeavesNoFile(t *testing.T) {
	sess := &fakeSession{handler: func(command string, stdout, stderr io.Writer) error {
		if strings.Contains(command, "sha256sum") {
			fmt.Fprintln(stdout, sumOf("what the workspace had"))
			return nil
		}
		if strings.Contains(command, "cat -- ") {
			fmt.Fprint(stdout, "something else")
		}
		return nil
	}}
	app, _, _ := testApp(t, sess)
	dir := t.TempDir()
	local := filepath.Join(dir, "f.txt")
	err := app.Run(context.Background(), []string{"website", "get", "f.txt", local})
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("err=%v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("no file (or temp) should remain: %v", entries)
	}
}

// PutCommand against a real bash: right checksum lands the file, wrong one
// leaves nothing behind and exits 3.
func TestPutCommandRealShell(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not found")
	}
	repo := t.TempDir()
	body := "a'b\"c $x `y`\n"
	ok := exec.Command("bash", "-c", PutCommand(repo, "sub dir/it's.txt", sumOf(body)))
	ok.Stdin = strings.NewReader(body)
	if out, err := ok.CombinedOutput(); err != nil {
		t.Fatalf("put: %v: %s", err, out)
	}
	got, err := os.ReadFile(filepath.Join(repo, "sub dir", "it's.txt"))
	if err != nil || string(got) != body {
		t.Fatalf("got %q, %v", got, err)
	}

	bad := exec.Command("bash", "-c", PutCommand(repo, "other.txt", sumOf("not this")))
	bad.Stdin = strings.NewReader(body)
	err = bad.Run()
	var exitErr *exec.ExitError
	if err == nil || !asExit(err, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("mismatch should exit 3, got %v", err)
	}
	entries, _ := os.ReadDir(repo)
	for _, e := range entries {
		if e.Name() != "sub dir" {
			t.Fatalf("leftover after mismatch: %s", e.Name())
		}
	}
}

func asExit(err error, target **exec.ExitError) bool {
	e, ok := err.(*exec.ExitError)
	if ok {
		*target = e
	}
	return ok
}

// SPDX-License-Identifier: Apache-2.0

package execx

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestCheckCommandSize(t *testing.T) {
	if err := CheckCommandSize(strings.Repeat("a", MaxArgBytes)); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	err := CheckCommandSize(strings.Repeat("a", MaxArgBytes+1))
	if !errors.Is(err, ErrCommandTooLong) {
		t.Fatalf("over the limit: %v", err)
	}
	if !strings.Contains(err.Error(), "bash -s") {
		t.Fatalf("error should say how to pipe instead: %v", err)
	}
}

func TestPromptFileNameIsShellSafe(t *testing.T) {
	name := PromptFileName("web", "it's a \"title\" $(x)", "11111111-2222")
	if !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(name) {
		t.Fatalf("unsafe name %q", name)
	}
}

// Round trip through a real bash: upload over stdin, read it back with the
// prelude, and check the bytes and that the file is gone afterwards.
func TestPromptUploadAndPreludeRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not found")
	}
	home := t.TempDir()
	prompt := "it's \"quoted\" $HOME `id` $(whoami) \\ back\\slash\nline two\n\ttab and 'single' quotes'''"
	name := PromptFileName("web", "t", "id1")

	up := exec.Command("bash", "-c", PromptUploadCommand(name))
	up.Env = append(os.Environ(), "HOME="+home)
	up.Stdin = strings.NewReader(prompt)
	out, err := up.CombinedOutput()
	if err != nil {
		t.Fatalf("upload: %v: %s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != strconv.Itoa(len(prompt)) {
		t.Fatalf("upload reported %q bytes, want %d", got, len(prompt))
	}
	info, err := os.Stat(filepath.Join(home, ".pcode", "prompts", name))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("prompt file mode %v, want 600", info.Mode().Perm())
	}

	// Same nesting as a real run: the prelude + CLI line inside WrapScript's
	// bash -lc, itself inside the session's bash -lc.
	inner := PromptPrelude(name) + "printf '%s' " + PromptArg
	run := exec.Command("bash", "-c", "bash -c "+BashQuote("bash -c "+BashQuote(inner)))
	run.Env = append(os.Environ(), "HOME="+home)
	got, err := run.Output()
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	// $(cat) drops trailing newlines; the prompt above has none.
	if string(got) != prompt {
		t.Fatalf("round trip changed the prompt:\n got %q\nwant %q", got, prompt)
	}
	if _, err := os.Stat(filepath.Join(home, ".pcode", "prompts", name)); !os.IsNotExist(err) {
		t.Fatalf("prompt file should be removed after reading, stat err=%v", err)
	}
}

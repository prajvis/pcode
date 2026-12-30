// SPDX-License-Identifier: Apache-2.0

package execx

import (
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
)

// runStdinScript runs StdinScript the way the workspace does: sshd hands the
// command string to a shell, which runs bash -lc on it.
func runStdinScript(t *testing.T, prelude, command string, stdin io.Reader) (string, int) {
	t.Helper()
	input, err := StdinScriptInput(prelude, command, stdin)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", "bash -lc "+BashQuote(StdinScript))
	cmd.Stdin = input
	out, err := cmd.CombinedOutput()
	code := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

func TestStdinScriptRunsCommandsExactlyAsSent(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name, command, stdin, want string
		code                       int
	}{
		{"heredoc delimiter on the last line", "cat <<'EOF'\nhello\nEOF", "", "hello", 0},
		{"trailing comment", "echo hi # comment", "", "hi", 0},
		{"single quotes and expansions", `x="it's"; echo "$x $((1+1)) '$x'"`, "", "it's 2 'it's'", 0},
		{"prelude runs first", "pwd", "", dir, 0},
		{"exit code", "echo out; exit 7", "", "out", 7},
		{"caller stdin reaches the command", "cat", "line one\nline two\n", "line one\nline two\n", 0},
		{"bash -s reads a piped script", "bash -s", "echo from-stdin-script\n", "from-stdin-script", 0},
		{"wrapper variables are gone", "echo p=${pcode_prelude-unset} c=${pcode_command-unset}", "", "p=unset c=unset", 0},
		{"own shells do not match pgrep -f", "echo marker_pc33 >/dev/null; pgrep -f marker_pc33 || echo no-match", "", "no-match", 0},
		{"over the argument limit", "x='" + strings.Repeat("a", 300000) + "'; echo len=${#x}", "", "len=300000", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdin io.Reader
			if tc.stdin != "" {
				stdin = strings.NewReader(tc.stdin)
			}
			out, code := runStdinScript(t, "cd "+BashQuote(dir), tc.command, stdin)
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Fatalf("exit %d output %q", code, out)
			}
		})
	}
}

func TestStdinScriptStopsWhenPreludeFails(t *testing.T) {
	out, code := runStdinScript(t, "cd /no/such/dir", "echo ran", nil)
	if code == 0 || strings.Contains(out, "ran") {
		t.Fatalf("exit %d output %q", code, out)
	}
}

func TestStdinScriptInputRejectsNUL(t *testing.T) {
	if _, err := StdinScriptInput("", "echo a\x00b", nil); !errors.Is(err, ErrCommandNUL) {
		t.Fatalf("err=%v", err)
	}
}

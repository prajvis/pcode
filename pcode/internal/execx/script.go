// SPDX-License-Identifier: Apache-2.0

package execx

import (
	"errors"
	"io"
	"strings"
)

// StdinScript is the remote command for pcode exec. The user's command never
// goes on the command line: the prelude and the command follow on stdin, each
// ended by NUL, then the caller's own stdin. read is a builtin that reads a
// pipe byte by byte, so it stops exactly at each NUL and the rest of stdin is
// left for the command. The command reaches bash exactly as sent, without
// another layer of quoting or a per-argument size limit, and it is not in the
// argv of sshd's shell or this bash, so `pkill -f <text from the command>`
// cannot kill the shell running it.
const StdinScript = `IFS= read -r -d '' pcode_prelude || exit 97; ` +
	`IFS= read -r -d '' pcode_command || exit 97; ` +
	`eval "unset pcode_prelude; ${pcode_prelude:-:}" || exit; ` +
	`eval "unset pcode_command; $pcode_command"`

// ErrCommandNUL is returned for a command StdinScript cannot frame.
var ErrCommandNUL = errors.New("command must not contain NUL bytes")

// StdinScriptInput is the stdin for StdinScript: prelude, command, then stdin
// (nil for none).
func StdinScriptInput(prelude, command string, stdin io.Reader) (io.Reader, error) {
	if strings.ContainsRune(prelude, 0) || strings.ContainsRune(command, 0) {
		return nil, ErrCommandNUL
	}
	head := strings.NewReader(prelude + "\x00" + command + "\x00")
	if stdin == nil {
		return head, nil
	}
	return io.MultiReader(head, stdin), nil
}

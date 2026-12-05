// SPDX-License-Identifier: Apache-2.0

package execx

import (
	"errors"
	"fmt"
)

// MaxArgBytes is Linux's limit for one argument (MAX_ARG_STRLEN, 128 KiB,
// including the trailing NUL). The remote command string reaches the
// workspace as a single `sh -c` argument, and an ai prompt reaches the CLI as
// a single argv entry, so both must stay under it. Going over fails with
// E2BIG and an exit status that says nothing useful, so pcode checks first.
const MaxArgBytes = 128*1024 - 1

// ErrCommandTooLong is returned before sending a command the workspace would
// reject with E2BIG.
var ErrCommandTooLong = errors.New("remote command too long")

// CheckCommandSize fails when the final remote command string would exceed
// the per-argument limit.
func CheckCommandSize(command string) error {
	if len(command) > MaxArgBytes {
		return fmt.Errorf("%w: %d bytes after quoting, the limit is %d bytes (one argument); pipe the script on stdin instead, e.g. pcode <alias> exec 'bash -s' < script.sh, or copy files with pcode <alias> put", ErrCommandTooLong, len(command), MaxArgBytes)
	}
	return nil
}

// PromptArg is the shell word an ai command line uses for the prompt. The
// prompt itself never goes on the command line: pcode uploads it to a file in
// the workspace over stdin and PromptPrelude reads it into this variable, so
// it is not shell-quoted (and multiplied) three times on the way.
const PromptArg = `"$pcode_prompt"`

// PromptFileName is the file name (under $HOME/.pcode/prompts) for one run's
// prompt. Only [A-Za-z0-9._-], so it needs no quoting.
func PromptFileName(alias, title, id string) string {
	return RunSlug(alias+"-"+title) + "-" + RunSlug(id) + ".txt"
}

func promptPath(name string) string {
	return `"$HOME/.pcode/prompts/` + name + `"`
}

// PromptUploadCommand writes stdin to the prompt file (mode 600) and prints
// its size in bytes so the caller can check nothing was lost.
func PromptUploadCommand(name string) string {
	p := promptPath(name)
	return `mkdir -p "$HOME/.pcode/prompts" && umask 077 && cat > ` + p + ` && wc -c < ` + p
}

// PromptCleanupCommand removes a prompt file that was uploaded but never read.
func PromptCleanupCommand(name string) string {
	return `rm -f ` + promptPath(name)
}

// PromptPrelude reads the uploaded prompt into $pcode_prompt and deletes the
// file. It goes in front of the ai command line.
func PromptPrelude(name string) string {
	p := promptPath(name)
	return `pcode_prompt="$(cat ` + p + `)" && rm -f ` + p + ` && `
}

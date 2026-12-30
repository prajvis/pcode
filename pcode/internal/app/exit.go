// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"

	"github.com/prajvis/pcode/pcode/internal/execx"
	"github.com/prajvis/pcode/pcode/internal/render"
)

func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	if errors.Is(err, context.Canceled) {
		return 130
	}
	if errors.Is(err, execx.ErrIdleTimeout) {
		return 4
	}
	if errors.Is(err, render.ErrIncomplete) {
		return 3
	}
	if errors.Is(err, render.ErrAgent) {
		return 2
	}
	var commandErr *commandExitError
	if errors.As(err, &commandErr) {
		return commandErr.status
	}
	return 1
}

// commandExitError is a pcode exec command that failed on the workspace. pcode
// exits with the command's own status, so callers can tell `git diff --quiet`
// (1) or grep (1, 2) from other failures. Only exec does this: other commands
// keep their fixed exit codes.
type commandExitError struct {
	err    error
	status int
}

func (e *commandExitError) Error() string { return e.err.Error() }
func (e *commandExitError) Unwrap() error { return e.err }

// execExitError marks a remote exit status as the command's own. A session that
// ended without a status (killed by a signal, connection lost) is 255, as with
// ssh.
func execExitError(err error) error {
	var remote interface{ ExitStatus() int }
	if !errors.As(err, &remote) {
		return err
	}
	status := remote.ExitStatus()
	if status <= 0 || status > 255 {
		status = 255
	}
	return &commandExitError{err: err, status: status}
}

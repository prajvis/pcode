// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/prajvis/pcode/pcode/internal/execx"
	"github.com/prajvis/pcode/pcode/internal/parse"
	"github.com/prajvis/pcode/pcode/internal/remote"
)

// in returns the stdin to forward to the remote command: App.Stdin when set
// (tests), otherwise os.Stdin when it is a pipe or a file. A terminal or
// /dev/null (both character devices) is not forwarded, so interactive use and
// callers without input behave as before.
func (a *App) in() io.Reader {
	if a.Stdin != nil {
		return a.Stdin
	}
	info, err := os.Stdin.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice != 0 {
		return nil
	}
	return os.Stdin
}

// stdinForRead is the reader for an explicit "-" (prompt file, put source).
func (a *App) stdinForRead() io.Reader {
	if a.Stdin != nil {
		return a.Stdin
	}
	return os.Stdin
}

// loadPrompt returns the prompt for an ai call: the inline text or the
// --prompt-file contents. Empty prompts and prompts that cannot fit in one
// argument are rejected here, before anything runs in the workspace.
func (a *App) loadPrompt(req parse.Request) (string, error) {
	prompt := req.Prompt
	if req.PromptFile != "" {
		var data []byte
		var err error
		if req.PromptFile == "-" {
			data, err = io.ReadAll(a.stdinForRead())
		} else {
			data, err = os.ReadFile(req.PromptFile)
		}
		if err != nil {
			return "", fmt.Errorf("read --prompt-file: %w", err)
		}
		prompt = string(data)
	}
	if strings.TrimSpace(prompt) == "" {
		if req.PromptFile != "" {
			return "", fmt.Errorf("prompt is empty (--prompt-file %s has no text); nothing was sent", req.PromptFile)
		}
		return "", fmt.Errorf("prompt is empty; nothing was sent")
	}
	if len(prompt) > execx.MaxArgBytes {
		return "", fmt.Errorf("prompt is %d bytes; the AI CLI gets it as one argument and Linux limits that to %d bytes. Put the long material in a file in the repo (pcode <alias> put) and point the prompt at it", len(prompt), execx.MaxArgBytes)
	}
	return prompt, nil
}

// uploadPrompt writes the prompt to a file in the workspace over stdin and
// returns the file name for execx.PromptPrelude.
func (a *App) uploadPrompt(ctx context.Context, sess remote.Session, alias, title, prompt string) (string, error) {
	id, err := NewUUID()
	if err != nil {
		return "", fmt.Errorf("prompt file id: %w", err)
	}
	name := execx.PromptFileName(alias, title, id)
	var out, errOut bytes.Buffer
	if err := sess.RunWithStdin(ctx, execx.PromptUploadCommand(name), strings.NewReader(prompt), &out, &errOut); err != nil {
		return "", fmt.Errorf("upload prompt: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	got, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil || got != len(prompt) {
		a.cleanupPrompt(sess, name)
		return "", fmt.Errorf("upload prompt: workspace got %q bytes, sent %d", strings.TrimSpace(out.String()), len(prompt))
	}
	return name, nil
}

func (a *App) cleanupPrompt(sess remote.Session, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultCleanupTimeout)
	defer cancel()
	_ = sess.Run(ctx, execx.PromptCleanupCommand(name), io.Discard, io.Discard)
}

func sha256Hex(r io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// put copies a local file (or stdin with "-") into the workspace. A relative
// remote path is relative to the alias repo. The file is written to a temp
// name, checked with sha256, then moved into place.
func (a *App) put(ctx context.Context, req parse.Request) error {
	rec, err := a.Reg.Get(req.Alias)
	if err != nil {
		return err
	}
	var body io.Reader
	var sum string
	var size int64
	if req.LocalPath == "-" {
		data, err := io.ReadAll(a.stdinForRead())
		if err != nil {
			return fmt.Errorf("put: read stdin: %w", err)
		}
		sum, size, _ = sha256Hex(bytes.NewReader(data))
		body = bytes.NewReader(data)
	} else {
		f, err := os.Open(req.LocalPath)
		if err != nil {
			return fmt.Errorf("put: %w", err)
		}
		defer f.Close()
		if info, err := f.Stat(); err == nil && info.IsDir() {
			return fmt.Errorf("put: %s is a directory; copy one file at a time (or tar it: tar -cf - dir | pcode %s exec 'tar -xf -')", req.LocalPath, rec.Alias)
		}
		if sum, size, err = sha256Hex(f); err != nil {
			return fmt.Errorf("put: read %s: %w", req.LocalPath, err)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("put: %w", err)
		}
		body = f
	}
	sess, err := a.dial(ctx, rec.Workspace)
	if err != nil {
		return err
	}
	defer sess.Close()
	cmd := PutCommand(rec.Repo, req.RemotePath, sum)
	var errOut bytes.Buffer
	if err := sess.RunWithStdin(ctx, cmd, body, io.Discard, &errOut); err != nil {
		return fmt.Errorf("put %s: %w: %s", req.RemotePath, err, strings.TrimSpace(errOut.String()))
	}
	fmt.Fprintf(a.err(), "put %d bytes -> %s (sha256 %s)\n", size, req.RemotePath, sum)
	return nil
}

// PutCommand builds the remote side of put.
func PutCommand(repo, remotePath, sum string) string {
	return "cd " + execx.BashQuote(repo) + " && p=" + execx.BashQuote(remotePath) +
		` && mkdir -p -- "$(dirname -- "$p")" && t="$p.pcode-put.$$" && cat > "$t"` +
		` && s=$(sha256sum < "$t" | cut -d' ' -f1) && if [ "$s" = ` + execx.BashQuote(sum) + ` ]; then mv -f -- "$t" "$p"; else rm -f -- "$t"; echo "sha256 mismatch: workspace got $s" >&2; exit 3; fi`
}

// GetSumCommand and GetCatCommand build the remote side of get.
func GetSumCommand(repo, remotePath string) string {
	return "cd " + execx.BashQuote(repo) + " && p=" + execx.BashQuote(remotePath) +
		` && if [ ! -f "$p" ]; then echo "no such file: $p" >&2; exit 1; fi && sha256sum < "$p" | cut -d' ' -f1`
}

func GetCatCommand(repo, remotePath string) string {
	return "cd " + execx.BashQuote(repo) + " && cat -- " + execx.BashQuote(remotePath)
}

// get copies a workspace file to a local path (or stdout with "-") and checks
// it against the workspace's sha256. A local file is only replaced when the
// copy matches.
func (a *App) get(ctx context.Context, req parse.Request) error {
	rec, err := a.Reg.Get(req.Alias)
	if err != nil {
		return err
	}
	sess, err := a.dial(ctx, rec.Workspace)
	if err != nil {
		return err
	}
	defer sess.Close()
	var sumOut, errOut bytes.Buffer
	if err := sess.Run(ctx, GetSumCommand(rec.Repo, req.RemotePath), &sumOut, &errOut); err != nil {
		return fmt.Errorf("get %s: %w: %s", req.RemotePath, err, strings.TrimSpace(errOut.String()))
	}
	want := strings.TrimSpace(sumOut.String())

	if req.LocalPath == "-" {
		h := sha256.New()
		w := io.MultiWriter(a.out(), h)
		errOut.Reset()
		if err := sess.Run(ctx, GetCatCommand(rec.Repo, req.RemotePath), w, &errOut); err != nil {
			return fmt.Errorf("get %s: %w: %s", req.RemotePath, err, strings.TrimSpace(errOut.String()))
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			return fmt.Errorf("get %s: sha256 mismatch (workspace %s, received %s); the file may have changed during the copy", req.RemotePath, want, got)
		}
		return nil
	}

	dir := filepath.Dir(req.LocalPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("get: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(req.LocalPath)+".pcode-get-*")
	if err != nil {
		return fmt.Errorf("get: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	h := sha256.New()
	counter := &countWriter{}
	errOut.Reset()
	runErr := sess.Run(ctx, GetCatCommand(rec.Repo, req.RemotePath), io.MultiWriter(tmp, h, counter), &errOut)
	closeErr := tmp.Close()
	if runErr != nil {
		return fmt.Errorf("get %s: %w: %s", req.RemotePath, runErr, strings.TrimSpace(errOut.String()))
	}
	if closeErr != nil {
		return fmt.Errorf("get: %w", closeErr)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		return fmt.Errorf("get %s: sha256 mismatch (workspace %s, received %s); the file may have changed during the copy", req.RemotePath, want, got)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("get: %w", err)
	}
	if err := os.Rename(tmpName, req.LocalPath); err != nil {
		return fmt.Errorf("get: %w", err)
	}
	fmt.Fprintf(a.err(), "got %d bytes <- %s (sha256 %s)\n", counter.n, req.RemotePath, got)
	return nil
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}

const defaultCleanupTimeout = 5 * time.Second

// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/prajvis/pcode/pcode/internal/config"
	"github.com/prajvis/pcode/pcode/internal/execx"
	"github.com/prajvis/pcode/pcode/internal/parse"
	"github.com/prajvis/pcode/pcode/internal/registry"
	"github.com/prajvis/pcode/pcode/internal/remote"
	"github.com/prajvis/pcode/pcode/internal/render"
	"github.com/prajvis/pcode/pcode/internal/threads"
)

type App struct {
	Cfg     config.Config
	Reg     *registry.Registry
	Threads *threads.Store
	Client  remote.Client
	Stdout  io.Writer
	Stderr  io.Writer
	// Stdin overrides os.Stdin (tests). See in().
	Stdin   io.Reader
	Version string
	Dial    func(ctx context.Context, workspace string) (remote.Session, error)
}

func New(cfg config.Config) *App {
	return &App{
		Cfg:     cfg,
		Reg:     registry.Open(cfg.RegistryFile),
		Threads: &threads.Store{Root: cfg.AIStateDir},
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
	}
}

func (a *App) Run(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "repo" && (len(args) == 1 || args[1] == "add" || args[1] == "list" || args[1] == "show" || args[1] == "remove" || args[1] == "--help") {
		return a.repo(args[1:])
	}
	if len(args) > 0 && args[0] == "pool" {
		return a.pool(ctx, args[1:])
	}
	if len(args) == 3 && args[0] == "clone" {
		_, err := a.external(ctx, args[2], args[1], false)
		return err
	}
	if len(args) >= 2 && args[1] == "read" && args[0] != "remove" && args[0] != "add" {
		return a.readSnapshot(ctx, args[0], args[2:])
	}
	req, err := parse.Parse(args)
	if err != nil {
		return err
	}
	if req.Alias != "" {
		unlock, err := a.beginManagedUse(req.Alias)
		if err != nil {
			return err
		}
		if unlock != nil {
			defer unlock()
		}
	}
	switch req.Kind {
	case parse.KindHelp:
		fmt.Fprint(a.out(), Usage())
		return nil
	case parse.KindVersion:
		v := a.Version
		if v == "" {
			v = "dev"
		}
		fmt.Fprintln(a.out(), "pcode "+v)
		return nil
	case parse.KindList:
		return a.list()
	case parse.KindAdd:
		return a.mutatePermanent(req.AddAlias, func() error { return a.add(req) })
	case parse.KindRemove:
		if handled, err := a.external(ctx, req.AddAlias, "", true); handled {
			return err
		}
		return a.mutatePermanent(req.AddAlias, func() error { return a.remove(req) })
	case parse.KindCreateHelp:
		fmt.Fprint(a.out(), CreateUsage())
		return nil
	case parse.KindCreateTemplates:
		return a.createTemplates(ctx)
	case parse.KindCreateShow:
		return a.createShow(ctx, req)
	case parse.KindCreate:
		return a.create(ctx, req)
	case parse.KindExec:
		return a.exec(ctx, req)
	case parse.KindPut:
		return a.put(ctx, req)
	case parse.KindGet:
		return a.get(ctx, req)
	case parse.KindAI:
		return a.ai(ctx, req)
	case parse.KindShell:
		return a.shell(ctx, req)
	case parse.KindThreads:
		return a.listThreads(req)
	case parse.KindLogs:
		return a.logs(ctx, req)
	case parse.KindVerify:
		return a.verify(ctx, req)
	case parse.KindStop:
		return a.stop(ctx, req)
	default:
		return fmt.Errorf("unhandled command")
	}
}

func Usage() string {
	return `pcode — run shell commands and AI inside a registered Coder workspace.

Work happens in the remote workspace, not the local sandbox. Use list for current aliases and pool acquire for development. Do not use c<alias>x, c<alias>ai,
or raw coder ssh.

USAGE
  pcode list
  pcode repo --help
  pcode pool --help
  pcode add --alias <alias> --workspace <workspace> --repo <repo> [--ai-cli cursor]
  pcode remove <alias>
  pcode create --help
  pcode version
  pcode <alias> read [--ref branch] <command>
  pcode clone https://github.com/owner/repo <alias>
  pcode pool acquire --repo repo[:alias] ...
  pcode <alias> exec <command>                 (stdin is forwarded)
  pcode <alias> put <local|-> <remote-path>
  pcode <alias> get <remote-path> <local|->
  pcode <alias> ai [--ai-cli <cli>] [--model <name>] <chat-title> <prompt>
  pcode <alias> ai [--ai-cli <cli>] [--model <name>] --prompt-file <path|-> <chat-title>
  pcode <alias> threads
  pcode <alias> verify
  pcode <alias> logs
  pcode <alias> shell
  pcode <alias> stop <chat-title>

COMMANDS
  list      Print registered aliases (alias, Coder workspace, repo, ai cli).
  add       Register or update an alias. Does not create the Coder workspace.
            --alias       short name, ^[a-z][a-z0-9_-]*$
            --workspace   Coder name or owner/name (e.g. my-app or owner/my-app)
            --repo        absolute repo path inside the workspace
            --ai-cli      cursor (default), codex, claude, or pi
  remove    Delete your reference clone or forget a standalone alias.
            Confirm with the user before running this. Also: pcode rm <alias>
  create    Create a Coder workspace from a template, then register the alias.
            Templates have many fields. Run pcode create --help and work with
            the user. Do not use this unless they asked to create a workspace.
  version   Print the pcode version. Also: pcode --version
  exec      Run a command after cd'ing into the alias repo. Also: pcode <alias> x
            Piped stdin is forwarded (a terminal or /dev/null is not):
              pcode web exec 'bash -s' < script.sh
              pcode web exec 'cat > notes.md' < notes.md
            The command is one shell argument in the workspace; Linux caps
            that at 128 KiB, so pipe long scripts instead of inlining them.
  put       Copy a local file (or stdin with -) into the workspace. A
            relative remote path is relative to the alias repo. Parent
            dirs are created; the file is checked with sha256 and only
            then moved into place.
  get       Copy a workspace file to a local path (or stdout with -),
            checked against the workspace's sha256.
  ai        Send a prompt to the alias AI CLI (cursor agent by default).
            --ai-cli cursor|codex|claude|pi overrides the alias' cli for this
            call only; omit it to use the alias default.
            --model <name> runs this call on another model. The name goes to
            the CLI unchanged, so use that CLI's names (cursor: gpt-5.3-codex,
            pi: fireworks/accounts/fireworks/models/<id>). Omit it to use the
            preset model (the CLI's configured default).
            --prompt-file <path|-> reads the prompt from a file or stdin
            instead of the command line. Empty prompts are rejected.
            The prompt is uploaded to the workspace as a file, never
            shell-quoted; it must stay under 128 KiB (one CLI argument).
            AGENTS: do not switch away from the preset model on your own.
            Ask the user and get their approval for the specific model
            before passing --model.
            Pi chats keep the last model they ran on; pass --model again (or
            start a new chat-title) to change it back.
            Same alias + same chat-title (+ same cli) resumes the stored
            thread; each cli keeps its own conversation under a chat-title.
            A different title starts a new chat. There is no follow command.
  threads   List stored chat titles and thread ids for the alias.
  verify    Start the workspace if needed, then pwd + git status in the repo.
  logs      Print the latest Coder build logs for the workspace.
  shell     Interactive SSH session into the workspace.
  stop      Stop a running ai job for this alias and chat title.
            Sends SIGTERM to the remote process group, then SIGKILL.
            If nothing is running, says so and exits 0.
            Cancelling the local pcode process also stops the remote agent.

EXIT CODES
  0   completed
  1   pcode/usage/connection error
  2   agent reported an error
  3   incomplete (stream ended without a result)
  4   idle timeout
  130 cancelled (signal)

REGISTRY
  TSV file, resolved in this order:
    $CODER_WORKSPACE_REFERENCE_FILE
    $CODER_RUNTIME_HOME/data/workspaces.tsv
    $PCODE_HOME/data/workspaces.tsv
    /shared/.prajvis-coder/data/workspaces.tsv  (if that directory exists)
    ${XDG_CONFIG_HOME:-$HOME/.config}/pcode/data/workspaces.tsv
  Format:
    # alias<TAB>workspace<TAB>repo<TAB>ai_cli
    web	my-website	/home/coder/website	cursor

AUTH
  Reuses coder login: CODER_URL and CODER_SESSION_TOKEN, or
  ~/.config/coderv2/url and ~/.config/coderv2/session.

EXAMPLES
  pcode list
  pcode repo --help
  pcode pool --help
  pcode web exec 'pwd && git status -sb'
  pcode web put ./fix.patch /tmp/fix.patch && pcode web exec 'git apply /tmp/fix.patch'
  pcode web get coverage.out ./coverage.out
  pcode web ai review "summarize the latest diff"
  pcode web ai --prompt-file brief.md feature
  pcode web ai review "now fix the comments you just found"
  pcode web ai --ai-cli pi review "second opinion on the same diff"
  pcode web ai --ai-cli pi --model fireworks/accounts/fireworks/models/kimi-k3 review "..."   (only after the user approved that model)
  pcode web stop review
`
}

func (a *App) list() error {
	if err := a.Reg.Ensure(); err != nil {
		return err
	}
	records, err := a.Reg.List()
	if err != nil {
		return err
	}
	managed, err := a.managedListRows()
	if err != nil {
		return err
	}
	if len(records) == 0 && len(managed) == 0 {
		fmt.Fprintln(a.out(), "No registered workspaces.")
		return nil
	}
	fmt.Fprintf(a.out(), "%-16s %-28s %-40s %s\n", "ALIAS", "WORKSPACE", "REPO", "AI")
	for _, rec := range records {
		fmt.Fprintf(a.out(), "%-16s %-28s %-40s %s\n", rec.Alias, rec.Workspace, rec.Repo, rec.AICLI)
	}
	for _, rec := range managed {
		fmt.Fprintf(a.out(), "%-16s %-28s %-40s %s\n", rec.Alias, rec.Workspace, rec.Repo, rec.AICLI)
	}
	return nil
}

func (a *App) add(req parse.Request) error {
	rec := registry.Record{
		Alias:     req.AddAlias,
		Workspace: req.Workspace,
		Repo:      req.Repo,
		AICLI:     req.AICLI,
	}
	if err := a.Reg.Upsert(rec); err != nil {
		return err
	}
	fmt.Fprintf(a.out(), "registered %s -> %s %s (%s)\n", rec.Alias, rec.Workspace, rec.Repo, rec.AICLI)
	return nil
}

func (a *App) remove(req parse.Request) error {
	if err := a.Reg.Remove(req.AddAlias); err != nil {
		return err
	}
	fmt.Fprintf(a.out(), "removed alias %s\n", req.AddAlias)
	return nil
}

func (a *App) exec(ctx context.Context, req parse.Request) error {
	rec, err := a.lookup(req.Alias)
	if err != nil {
		return err
	}
	sess, err := a.dial(ctx, rec.Workspace)
	if err != nil {
		return err
	}
	defer sess.Close()
	input, err := execx.StdinScriptInput("cd "+execx.BashQuote(rec.Repo), req.Command, a.in())
	if err != nil {
		return err
	}
	return execExitError(sess.RunWithStdin(ctx, execx.StdinScript, input, a.out(), a.err()))
}

func (a *App) shell(ctx context.Context, req parse.Request) error {
	rec, err := a.lookup(req.Alias)
	if err != nil {
		return err
	}
	sess, err := a.dial(ctx, rec.Workspace)
	if err != nil {
		return err
	}
	defer sess.Close()
	return sess.Shell(ctx)
}

func (a *App) listThreads(req parse.Request) error {
	rec, err := a.lookup(req.Alias)
	if err != nil {
		return err
	}
	rows, err := a.Threads.List(rec.Alias)
	if err != nil {
		return err
	}
	fmt.Fprint(a.out(), threads.FormatList(rows))
	return nil
}

func (a *App) logs(ctx context.Context, req parse.Request) error {
	rec, err := a.lookup(req.Alias)
	if err != nil {
		return err
	}
	client, err := a.client()
	if err != nil {
		return err
	}
	return client.Logs(ctx, rec.Workspace)
}

func (a *App) verify(ctx context.Context, req parse.Request) error {
	rec, err := a.lookup(req.Alias)
	if err != nil {
		return err
	}
	sess, err := a.dial(ctx, rec.Workspace)
	if err != nil {
		return err
	}
	defer sess.Close()
	cmd := "cd " + execx.BashQuote(rec.Repo) + " && pwd && git rev-parse --show-toplevel && git status -sb"
	if rec.Repo == "/home/coder" {
		cmd = "cd /home/coder && pwd"
	}
	if err := sess.Run(ctx, cmd, a.out(), a.err()); err != nil {
		return err
	}
	fmt.Fprintf(a.err(), "pcode: %s ok (%s -> %s)\n", rec.Alias, rec.Workspace, rec.Repo)
	return nil
}

func (a *App) ai(ctx context.Context, req parse.Request) error {
	rec, err := a.lookup(req.Alias)
	if err != nil {
		return err
	}
	prompt, err := a.loadPrompt(req)
	if err != nil {
		return err
	}
	sess, err := a.dial(ctx, rec.Workspace)
	if err != nil {
		return err
	}
	defer sess.Close()

	cli := config.NormalizeAICLI(rec.AICLI)
	if req.AICLI != "" {
		// One-off override; the alias keeps its registered ai cli.
		cli = config.NormalizeAICLI(req.AICLI)
	}
	title := strings.TrimSpace(req.Title)
	resume := ""
	if meta, err := a.Threads.Read(rec.Alias, title); err == nil {
		// Thread ids are per backend; never hand a cursor chat id to pi etc.
		if id := meta.ThreadFor(cli); id != "" {
			resume = id
			fmt.Fprintf(a.err(), "resuming chat %s (%s, %s)\n", title, resume, cli)
		} else if strings.TrimSpace(meta.ThreadID) != "" {
			fmt.Fprintf(a.err(), "chat %s has no %s conversation yet; starting one (other backends keep theirs)\n", title, cli)
		}
	}

	if err := a.refuseIfRunning(ctx, sess, rec.Alias, title); err != nil {
		return err
	}

	// The prompt travels as a file, not as shell-quoted text on the command
	// line (which tripled every quote and hit the 128 KiB argument limit).
	promptName, err := a.uploadPrompt(ctx, sess, rec.Alias, title, prompt)
	if err != nil {
		return err
	}

	switch cli {
	case "cursor":
		if resume == "" {
			fmt.Fprintf(a.err(), "creating cursor chat %s…\n", title)
			out, err := sess.Output(ctx, "cd "+execx.BashQuote(rec.Repo)+" && unset CURSOR_AGENT_OUTPUT_FORMAT CURSOR_OUTPUT_FORMAT && "+a.Cfg.CursorCommand+" create-chat")
			if err != nil {
				a.cleanupPrompt(sess, promptName)
				return fmt.Errorf("create cursor chat: %w", err)
			}
			id, ok := ExtractUUID(out)
			if !ok {
				a.cleanupPrompt(sess, promptName)
				return fmt.Errorf("create cursor chat: no chat id in output: %s", strings.TrimSpace(out))
			}
			resume = id
			if err := a.Threads.Write(rec.Alias, title, cli, rec.Workspace, rec.Repo, resume); err != nil {
				return err
			}
		}
		fmt.Fprintf(a.err(), "sending prompt…\n")
		if err := a.runCursor(ctx, sess, rec, promptName, req.Model, resume, title); err != nil {
			return err
		}
		return a.Threads.Write(rec.Alias, title, cli, rec.Workspace, rec.Repo, resume)
	case "codex":
		threadID, err := a.runCodex(ctx, sess, rec, promptName, req.Model, resume, title)
		if err != nil {
			return err
		}
		if threadID == "" {
			threadID = resume
		}
		if threadID == "" {
			return fmt.Errorf("codex did not return a thread id")
		}
		return a.Threads.Write(rec.Alias, title, cli, rec.Workspace, rec.Repo, threadID)
	case "pi":
		if resume == "" {
			id, err := NewUUID()
			if err != nil {
				return fmt.Errorf("create pi session id: %w", err)
			}
			resume = id
			fmt.Fprintf(a.err(), "creating pi chat %s (%s)…\n", title, resume)
			// Persist before the run so a retry after a failure continues the
			// same Pi session (pi --session-id creates it on first use).
			if err := a.Threads.Write(rec.Alias, title, cli, rec.Workspace, rec.Repo, resume); err != nil {
				return err
			}
		}
		fmt.Fprintf(a.err(), "sending prompt…\n")
		if err := a.runPi(ctx, sess, rec, promptName, req.Model, resume, title); err != nil {
			return err
		}
		return a.Threads.Write(rec.Alias, title, cli, rec.Workspace, rec.Repo, resume)
	case "claude":
		cmd := execx.PromptPrelude(promptName) + "cd " + execx.BashQuote(rec.Repo) + " && " + a.Cfg.ClaudeCommand + ModelFlag(req.Model) + " " + execx.PromptArg
		return a.runPlain(ctx, sess, rec.Alias, title, cmd)
	default:
		a.cleanupPrompt(sess, promptName)
		return fmt.Errorf("unsupported ai cli %q (cursor, codex, claude, pi)", cli)
	}
}

func (a *App) runCursor(ctx context.Context, sess remote.Session, rec registry.Record, promptName, model, resume, title string) error {
	flags := "-p"
	if a.Cfg.CursorStream {
		flags += " --output-format stream-json --stream-partial-output"
	} else {
		flags += " --output-format text"
	}
	if a.Cfg.CursorForce {
		flags += " --force"
	}
	flags += ModelFlag(model)
	inner := execx.PromptPrelude(promptName) + "cd " + execx.BashQuote(rec.Repo) + " && unset CURSOR_AGENT_OUTPUT_FORMAT CURSOR_OUTPUT_FORMAT && " + a.Cfg.CursorCommand + " " + flags
	if resume != "" {
		inner += " --resume " + execx.BashQuote(resume)
	}
	inner += " " + execx.PromptArg
	cmd := execx.WrapScript(rec.Alias, title, inner)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stdinR, stdinW := io.Pipe()
	defer stdinW.Close()
	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		err := sess.RunWithStdin(runCtx, cmd, stdinR, pw, a.err())
		_ = pw.CloseWithError(err)
		errCh <- err
	}()

	dec := &render.CursorDecoder{}
	var rendered bytes.Buffer
	src := io.Reader(pr)
	copyErrCh := make(chan error, 1)
	if a.Cfg.IdleTimeout > 0 {
		ipr, ipw := io.Pipe()
		go func() {
			err := execx.CopyIdleBusy(runCtx, pr, ipw, a.Cfg.IdleTimeout, dec.Busy)
			_ = ipw.CloseWithError(err)
			copyErrCh <- err
		}()
		src = ipr
	} else {
		copyErrCh <- nil
	}
	resultCh := make(chan struct{})
	var resultOnce sync.Once
	dec.OnResult = func() { resultOnce.Do(func() { close(resultCh) }) }
	stopGrace := a.startStreamGrace(resultCh, cancel, stdinW, pr, pw)
	res := dec.Render(src, io.MultiWriter(a.out(), &rendered))
	stopGrace()
	copyErr := <-copyErrCh

	idle := errors.Is(copyErr, execx.ErrIdleTimeout)
	parentCancel := ctx.Err() != nil
	if idle || parentCancel || res.Err != nil || !res.Completed {
		cancel()
		_ = stdinW.Close()
		_ = pr.Close()
		_ = pw.Close()
		a.killRemote(sess, rec.Alias, title)
	}
	runErr := waitErr(errCh, 8*time.Second)
	if runErr != nil && strings.Contains(runErr.Error(), "timed out waiting") {
		cancel()
		_ = stdinW.Close()
		_ = pr.Close()
		_ = pw.Close()
		a.killRemote(sess, rec.Alias, title)
	}
	if idle {
		return fmt.Errorf("%w after %s", execx.ErrIdleTimeout, a.Cfg.IdleTimeout)
	}
	if parentCancel {
		return ctx.Err()
	}
	if res.Err != nil {
		return res.Err
	}
	if res.Completed {
		return nil
	}
	if runErr != nil {
		return runErr
	}
	return fmt.Errorf("%w: no result event", render.ErrIncomplete)
}

// ModelFlag returns " --model '<name>'" for a non-empty model, else "". Every
// supported CLI (cursor agent, pi, codex exec, claude) takes --model; the name
// is passed through unchanged because each CLI has its own model names.
func ModelFlag(model string) string {
	if strings.TrimSpace(model) == "" {
		return ""
	}
	return " --model " + execx.BashQuote(model)
}

// PiCommandLine builds the remote shell command for one Pi run. It runs the
// `pi` found on the workspace PATH and reads the prompt from the uploaded
// prompt file promptName (see execx.PromptPrelude).
func PiCommandLine(repo, promptName, model, sessionID string) string {
	inner := execx.PromptPrelude(promptName) + "cd " + execx.BashQuote(repo) + " && pi --mode json --session-id " + execx.BashQuote(sessionID)
	inner += ModelFlag(model)
	return inner + " -- " + execx.PromptArg
}

func (a *App) runPi(ctx context.Context, sess remote.Session, rec registry.Record, promptName, model, sessionID, title string) error {
	cmd := execx.WrapScript(rec.Alias, title, PiCommandLine(rec.Repo, promptName, model, sessionID))

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stdinR, stdinW := io.Pipe()
	defer stdinW.Close()
	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		err := sess.RunWithStdin(runCtx, cmd, stdinR, pw, a.err())
		_ = pw.CloseWithError(err)
		errCh <- err
	}()

	dec := &render.PiDecoder{}
	src := io.Reader(pr)
	copyErrCh := make(chan error, 1)
	if a.Cfg.IdleTimeout > 0 {
		ipr, ipw := io.Pipe()
		go func() {
			err := execx.CopyIdleBusy(runCtx, pr, ipw, a.Cfg.IdleTimeout, dec.Busy)
			_ = ipw.CloseWithError(err)
			copyErrCh <- err
		}()
		src = ipr
	} else {
		copyErrCh <- nil
	}
	resultCh := make(chan struct{})
	var resultOnce sync.Once
	dec.OnComplete = func() { resultOnce.Do(func() { close(resultCh) }) }
	stopGrace := a.startStreamGrace(resultCh, cancel, stdinW, pr, pw)
	res := dec.Render(src, a.out())
	stopGrace()
	copyErr := <-copyErrCh

	idle := errors.Is(copyErr, execx.ErrIdleTimeout)
	parentCancel := ctx.Err() != nil
	if idle || parentCancel || res.Err != nil || !res.Completed {
		cancel()
		_ = stdinW.Close()
		_ = pr.Close()
		_ = pw.Close()
		a.killRemote(sess, rec.Alias, title)
	}
	runErr := waitErr(errCh, 8*time.Second)
	if runErr != nil && strings.Contains(runErr.Error(), "timed out waiting") {
		cancel()
		_ = stdinW.Close()
		_ = pr.Close()
		_ = pw.Close()
		a.killRemote(sess, rec.Alias, title)
	}
	if idle {
		return fmt.Errorf("%w after %s", execx.ErrIdleTimeout, a.Cfg.IdleTimeout)
	}
	if parentCancel {
		return ctx.Err()
	}
	if res.Err != nil {
		return res.Err
	}
	if res.Completed {
		return nil
	}
	if runErr != nil {
		return runErr
	}
	return fmt.Errorf("%w: no agent_settled event", render.ErrIncomplete)
}

func (a *App) runCodex(ctx context.Context, sess remote.Session, rec registry.Record, promptName, model, resume, title string) (string, error) {
	flags := "--json"
	if a.Cfg.CodexForce {
		flags += " --dangerously-bypass-approvals-and-sandbox"
	}
	flags += ModelFlag(model)
	inner := execx.PromptPrelude(promptName) + "cd " + execx.BashQuote(rec.Repo) + " && " + a.Cfg.CodexCommand + " exec " + flags
	if resume != "" {
		inner += " resume " + execx.BashQuote(resume)
	}
	inner += " " + execx.PromptArg
	cmd := execx.WrapScript(rec.Alias, title, inner)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stdinR, stdinW := io.Pipe()
	defer stdinW.Close()
	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		err := sess.RunWithStdin(runCtx, cmd, stdinR, pw, a.err())
		_ = pw.CloseWithError(err)
		errCh <- err
	}()
	dec := &render.CodexDecoder{}
	resultCh := make(chan struct{})
	var resultOnce sync.Once
	dec.OnComplete = func() { resultOnce.Do(func() { close(resultCh) }) }
	stopGrace := a.startStreamGrace(resultCh, cancel, stdinW, pr, pw)
	res := dec.Render(pr, a.out())
	stopGrace()
	parentCancel := ctx.Err() != nil
	if parentCancel || res.Err != nil {
		cancel()
		_ = stdinW.Close()
		_ = pr.Close()
		_ = pw.Close()
		a.killRemote(sess, rec.Alias, title)
	}
	runErr := waitErr(errCh, 8*time.Second)
	if parentCancel {
		return res.ThreadID, ctx.Err()
	}
	if res.Err != nil {
		return res.ThreadID, res.Err
	}
	if res.Completed {
		return res.ThreadID, nil
	}
	if runErr != nil {
		return res.ThreadID, runErr
	}
	return res.ThreadID, nil
}

func (a *App) runPlain(ctx context.Context, sess remote.Session, alias, title, inner string) error {
	cmd := execx.WrapScript(alias, title, inner)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stdinR, stdinW := io.Pipe()
	defer stdinW.Close()
	err := sess.RunWithStdin(runCtx, cmd, stdinR, a.out(), a.err())
	if ctx.Err() != nil {
		cancel()
		_ = stdinW.Close()
		a.killRemote(sess, alias, title)
		return ctx.Err()
	}
	return err
}

func (a *App) stop(ctx context.Context, req parse.Request) error {
	rec, err := a.lookup(req.Alias)
	if err != nil {
		return err
	}
	sess, err := a.dial(ctx, rec.Workspace)
	if err != nil {
		return err
	}
	defer sess.Close()
	return sess.Run(ctx, execx.KillScript(rec.Alias, req.Title), a.out(), a.err())
}

func (a *App) refuseIfRunning(ctx context.Context, sess remote.Session, alias, title string) error {
	out, err := sess.Output(ctx, execx.IsRunningScript(alias, title))
	if err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == execx.RunStatusActive {
			return fmt.Errorf("ai run already in progress; stop it with: pcode %s stop %s", alias, title)
		}
	}
	return nil
}

func (a *App) killRemote(sess remote.Session, alias, title string) {
	kctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = sess.Run(kctx, execx.KillScript(alias, title), io.Discard, io.Discard)
}

func (a *App) startStreamGrace(notify <-chan struct{}, cancel context.CancelFunc, stdinW *io.PipeWriter, pr *io.PipeReader, pw *io.PipeWriter) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-notify:
		case <-done:
			return
		}
		grace := a.Cfg.StreamGrace
		if grace <= 0 {
			grace = 10 * time.Second
		}
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancel()
			_ = stdinW.Close()
			_ = pr.Close()
			_ = pw.Close()
		case <-done:
		}
	}()
	return func() {
		select {
		case <-done:
		default:
			close(done)
		}
	}
}

func waitErr(ch <-chan error, d time.Duration) error {
	select {
	case err := <-ch:
		return err
	case <-time.After(d):
		return fmt.Errorf("timed out waiting for remote session to exit")
	}
}

func (a *App) dial(ctx context.Context, workspace string) (remote.Session, error) {
	if a.Dial != nil {
		return a.Dial(ctx, workspace)
	}
	client, err := a.client()
	if err != nil {
		return nil, err
	}
	return client.Dial(ctx, workspace)
}

func (a *App) client() (remote.Client, error) {
	if a.Client != nil {
		return a.Client, nil
	}
	client, err := remote.Connect(a.Cfg.StartTimeout, a.Cfg.StartPoll)
	if err != nil {
		return nil, err
	}
	a.Client = client
	return client, nil
}

func (a *App) out() io.Writer {
	if a.Stdout != nil {
		return a.Stdout
	}
	return os.Stdout
}

func (a *App) err() io.Writer {
	if a.Stderr != nil {
		return a.Stderr
	}
	return os.Stderr
}

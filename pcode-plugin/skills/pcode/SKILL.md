---
name: pcode
description: >-
  Do coding, git, tests, and AI work inside the user's Coder remote workspace.
  Use eagerly when they mention Coder, a remote workspace, a workspace alias,
  a hosted repo, or want implementation on the workspace.
  You are the manager/reviewer. Decide per task whether the workspace AI
  (`pcode <alias> ai`) writes the code or you do it with `pcode <alias> exec`
  and `put`; follow what the user asked. Start with `pcode list`. Reuse the
  same chat name to continue; a new name starts a new chat.
  If several aliases could match, ask. If none exists, register one after confirming.
---

# pcode

The repo lives in a Coder workspace. That workspace is the execution
environment. Do not implement in this local sandbox, even if a checkout exists
on this machine.

1. `pcode list` — pick the alias. Ask if more than one could fit.
2. Shell: `pcode web exec 'pwd && git status -sb'`
3. AI: `pcode web ai review "look at the latest diff"`
4. Same chat name continues that conversation. A new name starts a new one. Prefer continuing when working on the same topic. Create a separate one for code reviews.

## Who writes the code

You are the manager and reviewer either way. Who types the code depends on
the work and on what the user told you:

- If the user says to do it yourself, do it yourself with `exec` and `put`.
- Larger new implementation: brief the workspace AI (below) and review what
  it did.
- Small fixes, follow-ups after an AI run (lint, review findings, small
  breakages), and runs that died: do them yourself. Do not start another AI
  round for a three-line fix.

Work in a separate git worktree when other work may be using the main
checkout, e.g. `git worktree add -b <branch> ~/wt/<name> origin/master`.

## Briefing the workspace AI

One task per brief, in this shape. Put the brief in a file and send it with
`--prompt-file` so nothing gets mangled by shell quoting:

```text
TASK: one sentence, the outcome.
WHERE: repo path / worktree, files and functions to start from.
CONTEXT: what exists, why the change is needed, decisions already made.
CHANGE: the expected design, step by step.
DON'T: things to leave alone (other files, APIs, migrations, commits, pushes).
VERIFY: exact build/test commands that must pass.
REPORT: what to answer with (files changed, test output, open questions).
```

```bash
pcode web ai --prompt-file brief.md feature
```

Then:

1. Wait for that run to finish. Continue the same chat name for follow-ups.
2. Review it yourself before reporting: `pcode <alias> exec 'git diff'`, the
   changed files, build and test output, and whether the DON'T list held.
   Treat any AI review as a starting point and check its findings against
   the code.
3. Only then tell the user it is done.

Do not have two executors modifying the same repo at once. While a workspace
agent is implementing, do not run build/test/git writes or edit code in
parallel unless you need read-only monitoring.

Simple read-only questions (`pwd`, `git status`, `grep`) can be `exec` without
an AI delegate.

If you are unsure about a flag, run `pcode --help`. Do not call help on every
turn. Do not invent wrappers. Do not `coder ssh`. If `pcode` fails, stop and
report it.

## Files, scripts and long input

The remote command is one shell argument and Linux caps one argument at
128 KiB. Do not inline files, patches or long scripts into the command, and
do not base64 them through the command line. Use stdin or `put` instead:

```bash
pcode web exec 'bash -s' < script.sh                 # run a local script
pcode web exec 'cat > notes.md' < notes.md           # write a file (piped stdin is forwarded)
pcode web put ./fix.patch /tmp/fix.patch             # copy a file, sha256-checked
pcode web exec 'git apply /tmp/fix.patch'
pcode web get coverage.out ./coverage.out            # copy a file back, sha256-checked
printf '%s' "$text" | pcode web put - docs/note.md   # put from stdin
```

- A relative remote path for `put`/`get` is relative to the alias repo.
- `put` creates parent directories and only replaces the target when the
  checksum matches.
- Stdin is forwarded only when it is a pipe or a file, not a terminal or
  `/dev/null`.
- Commands over the limit fail with "remote command too long" before
  anything runs.

AI prompts go to the workspace as a file, not through the shell, so quotes
and backticks arrive as written. A prompt must stay under 128 KiB (the CLI
gets it as one argument); for more, `put` the material into the repo and
point the prompt at it. Empty prompts are refused.

## Backend and model

- `--ai-cli cursor|codex|claude|pi` picks the CLI for one call; omit it to use
  the alias default. Each CLI keeps its own chat under a chat name.
- `--model <name>` picks the model for one call, using that CLI's model names.
  Use the preset model unless the user has approved a specific other model for
  this work. Ask first; do not switch models on your own.

## Stop a run

Cancelling the local `pcode <alias> ai` job (Ctrl-C, SIGTERM, SIGHUP, or
the client aborting) stops the remote agent too.

To stop a run explicitly:

```bash
pcode web stop review
```

If nothing is running, it says so and exits 0. A second `ai` on the same
alias and chat title is refused while a run is still alive; stop it first.

## Register or create

Existing workspace:

```bash
pcode add --alias web --workspace my-website --repo /home/coder/website
pcode web verify
```

New workspace: only if they asked. Run `pcode create --help` and follow it
with the user.

## Remove alias

Do not remove an alias on your own. Confirm with the user first, including
which alias. `remove` (also `rm`) drops the local alias only; it does not
delete the Coder workspace.

```bash
pcode remove web
```

If `pcode` is missing, source `/shared/.bashrc` and retry. If it is still
missing:

```bash
bash <plugin-root>/scripts/install-path.sh --target-root /shared
source /shared/.bashrc
```

If `<plugin-root>/bin/pcode` itself does not exist, install it and retry:
`<plugin-root>/bin/pcode-install` (or `--dir` to a writable directory on PATH).

Auth is whatever `coder login` already set. AI keys live as Coder user secrets
inside the workspace.

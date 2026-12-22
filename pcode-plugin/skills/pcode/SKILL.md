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

1. `pcode list` — check `pcode pool list` and `pcode repo list` before choosing a worker.
2. Shell: `pcode web exec 'pwd && git status -sb'`
3. AI: `pcode web ai review "look at the latest diff"`
4. Same chat name continues that conversation. A new name starts a new one. Prefer continuing when working on the same topic. Create a separate one for code reviews.

## Shared workspace pool (when configured)

- Only enroll a worker the owner designates, using `pcode pool register --workspace work-1` for example. Names do not determine membership. `pcode pool unregister --workspace work-1` removes an idle worker without deleting the alias.
- `pcode pool list` shows slots and leases without tokens. Never target a
  pool alias directly without your lease. Never use the pool for clusters.
  Use a unique task slug. Repeat `--repo` to keep one task together. Different
  tasks can share the worker and even the repo in separate worktrees. Never
  touch a sibling task's paths or processes. Use task-specific chat names,
  ports and Docker project names. Pool Git operations lock shared clones.
- Workers default to three tasks. Set a limit with `pcode pool register --workspace work-1 --capacity 3`.
  Acquire prefers less repo overlap, then fewer worktrees/tasks, then cached repos.
  When full it queues FIFO for up to 10 minutes; use `--wait 0` for no wait or
  `--wait 30m` for a longer wait. Keep the waiting process running.
- Prajvis supplies `CONVERSATION_ID`; pcode always uses it over any flag.
  Outside Prajvis, if that variable is absent or empty, pass the same stable
  `--conversation-id` on acquire, add, heartbeat, release and recover. Never
  change the environment to impersonate another conversation. Check the
  ConversationID in `pcode pool list` before resuming. Keep lease management
  in the owning conversation, even when other agents do part of the work.
- If returning later, keep your token file in private persistent caller storage
  and leave the task leased. Check `pcode pool list`, then heartbeat the same
  task with the original token and resume in its existing paths. Do not acquire
  again. Hours of inactivity do not free a slot or transfer ownership.
- Check `pcode repo show console`. For a missing repo, verify its SSH URL and
  register it once with `pcode repo add console git@example.org:team/console.git`
  (example only). `pcode repo remove console` forgets an idle mapping, not clones.
  Never edit registry files. `pool add` checks out another registered repo.
- In the caller shell use `d=$(mktemp -d)` and keep the path across calls.
  Run `pcode pool acquire --repo console --task fix-menu --token-file "$d/token"`.
  Never print the token or send it to the worker. Without --token-file acquire
  prints a secret. Use the returned Alias and each Worktrees entry's Path and
  Branch: `pcode <Alias> exec 'cd <Path> && git status -sb'`. Do not switch branches.
- Extend with `pcode pool add --task fix-menu --repo main --token-file "$d/token"`.
  Run `pcode pool heartbeat --task fix-menu --token-file "$d/token"` periodically.
  Stop writers, push changes, then `pcode pool release --task fix-menu --token-file "$d/token"`.
  Remove your private token file only after successful release.
- Acquire and add use the remote default branch. To override it for one repo
  include `--base console=release/stable` with `--repo console`. Repeat per repo.
- Keep the token on release failure. Inspect `git status --short --ignored`
  in every worktree and push outstanding commits. Only for verified disposable
  ignored root directories you generated across all repos, retry release with
  `--clean node_modules,dist` (select only needed names; also supports build and
  coverage). Never force-clean, reset or remove unknown files.
- For an interrupted lease or lost token, `pcode pool recover --task fix-menu`
  previews the reservation. Never edit state. Ask the operator to confirm the
  owner and all writers have stopped and work is preserved. Only then pass
  `--confirm` with the current preview fingerprint and `--writers-stopped`.
  Recovery requires 15 minutes idle and safe worktrees. Age alone is not consent.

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
checkout. For pool tasks use the returned worktrees, already based on the
remote default or explicit override.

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

Do not have two executors modifying the same worktree at once. While a workspace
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

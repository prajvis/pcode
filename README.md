# pcode

pcode is a CLI for AI agents. It lets an agent run shell commands and AI
coding tools inside Coder workspaces. A manager agent can brief coding
agents in parallel worktrees, then review their diffs, without doing the
implementation in its own session.

It is meant to be called by agents, not typed by people. The plugin ships
a skill that tells the agent when and how to use it. You can call it from
[Prajvis](https://prajvis.com) agents, where we use it for our own
engineering work, and from Claude Code, Cursor and Codex.

It talks to a Coder deployment you already use. Authentication is
`coder login`; pcode reuses that session.

## Requirements

- A [Coder](https://coder.com/) deployment (self-hosted or Coder Cloud)
- The [Coder CLI](https://github.com/coder/coder) installed and `coder login` completed against your URL

## Install

### Plugin (Prajvis, Claude Code, Cursor, Codex)

Install the `pcode-plugin/` directory as a plugin, then run
`pcode-plugin/bin/pcode-install` once. It downloads the latest GitHub release and writes the release binary
to `pcode-plugin/bin/pcode`, which is the command on PATH (linux and
darwin, amd64 and arm64). `bin/pcode` is not stored in git.

If the plugin directory is not writable, pass `--dir` (or set
`PCODE_INSTALL_DIR`) to a writable directory that is on PATH:

```bash
pcode-plugin/bin/pcode-install --dir ~/.local/bin
```

A local build writes the same path:

```bash
bash pcode/build.sh
```

### Shell

Download a release tarball from
https://github.com/prajvis/pcode/releases, extract it, and put `pcode`
on your `PATH`. Or clone this repository and build (see below).

Because `go.mod` contains `replace` directives for Coder's Tailscale and
gVisor forks, `go install ...@latest` is not supported.

## Quickstart

```bash
pcode add --alias web --workspace my-website --repo /home/coder/website
pcode list
pcode web exec 'pwd && git status -sb'
pcode web exec 'bash -s' < script.sh          # piped stdin is forwarded
pcode web put ./fix.patch /tmp/fix.patch      # sha256-checked copy in
pcode web get coverage.out ./coverage.out     # sha256-checked copy out
pcode web ai feature "implement the change; run tests; do not push"
pcode web ai --prompt-file brief.md feature   # prompt from a file or - for stdin
pcode web stop feature
pcode web verify
pcode remove web
```

The remote command is one shell argument, and Linux caps one argument at
128 KiB; pcode refuses longer commands with a clear error. Send scripts and
files on stdin or with `put` instead. AI prompts are uploaded to the
workspace as a file and never shell-quoted; empty prompts are refused.

`stop` kills a remote ai run for that alias and chat name. Cancelling
the local `pcode` process (Ctrl-C, SIGTERM, SIGHUP) also stops the
remote agent. A second `ai` on the same alias and title is refused
while a run is still alive.

Exit codes: 0 completed, 1 pcode/usage/connection error, 2 agent error,
3 incomplete (no result event), 4 idle timeout, 130 cancelled (signal).

`create` provisions a Coder workspace from a template; see
`pcode create --help`. Confirm with the user before `remove`. `remove`
drops the local alias only; it does not delete the Coder workspace.

Same alias and chat name resume a thread. A new name starts a new chat;
use a separate name for review.

## Registry

Aliases live in a TSV file, not in this repository. The path is resolved
in this order:

1. `$CODER_WORKSPACE_REFERENCE_FILE` if set
2. `$CODER_RUNTIME_HOME/data/workspaces.tsv` if `CODER_RUNTIME_HOME` is set
3. `$PCODE_HOME/data/workspaces.tsv` if `PCODE_HOME` is set
4. `/shared/.prajvis-coder/data/workspaces.tsv` if that directory exists
5. `${XDG_CONFIG_HOME:-$HOME/.config}/pcode/data/workspaces.tsv`

```text
# alias<TAB>workspace<TAB>repo<TAB>ai_cli
web	my-website	/home/coder/website	cursor
home	alice/home-lab	/home/coder/home	cursor
```

## Shared workspace pool

For trusted cooperating agents using **one** Coder account and one shared
registry path. Use the same Unix identity on a filesystem with cross-client
`flock` and atomic rename. Separate local registries cannot coordinate.
Membership is explicit. There is no naming convention or worker count limit.
Register a Coder workspace by name, or use an existing pcode alias rooted at
`/home/coder`. For a new bare name the command also creates a matching alias.
Registration pins the workspace ID; replacing a workspace requires unregistering
and registering again. Ordinary aliases never opt in automatically.

```sh
pcode pool register --workspace work-1 --capacity 3
pcode pool list
```

`pcode pool unregister --workspace work-1` removes an idle worker from the
pool without deleting its alias, workspace, or files. Before switching from
the original 0.2.0 build, release all leases, update every client and register
workers explicitly. Use `pcode-install --force --release 0.2.0` for this rebuild.

Provisioning is separate. With a repo-free template, `pcode create` defaults
to `/home/coder` when neither `--repo` nor a Directory Name parameter is
supplied. Verification there checks the directory, not Git. Workspaces need
Bash, flock, Git, persistent home storage and noninteractive SSH access to approved
remotes. Register each verified origin once through the CLI. Never edit the registry directly.

```sh
pcode repo add console git@example.org:team/console.git
pcode repo list
pcode repo show console
```

Repeating an identical add is safe. `pcode repo remove console` forgets an idle
mapping without deleting clones. Use a fresh slug for a different origin because
cached clones with mismatched origins are never repointed.

Use canonical SSH URLs, one slug per repo. No clusters repositories. Slugs
are lowercase letters, digits, `_` or `-`, starting alphanumeric, max 63.
Don't remap aliases or origins while leased. The CLI won't prevent unrelated
manual execs or different URLs reaching the same repository.

```sh
# Caller shell; keep the private file across calls. Never enable xtrace.
umask 077
pcode pool list
d=$(mktemp -d) || exit 1
lease_file=$d/token
pcode pool acquire --repo console --task fix-menu --token-file "$lease_file" || exit 1
pcode pool heartbeat --token-file "$lease_file" --task fix-menu
# Run pcode <Alias> exec 'cd <Path> && ...' and push HEAD to the returned Branch.
pcode pool release --token-file "$lease_file" --task fix-menu && rm -- "$lease_file"
```

Every new lease records `ConversationID`. Prajvis sets `CONVERSATION_ID` in
its sandbox. A nonempty environment value always wins over `--conversation-id`,
even if invalid. Outside Prajvis, if the variable is empty or absent, pass a
stable ID such as `--conversation-id client:42` on acquire, add, heartbeat,
release and recover. Use 1–256 ASCII characters starting with a letter or digit,
then letters, digits or `_.:@/-`. List and registry commands need no ID.
The ID is visible in `pool list`; it is not a secret or authentication. This
is a cooperative guard, not a security boundary against a caller controlling
the environment. Keep the token private. A different conversation cannot add,
heartbeat or release even with the token. Only the owner can confirm recovery
for a bound lease; older unbound leases require the checked recovery flow.
Conversation deletion does not automatically release a lease.

`pool list` reports Capacity, Tasks and Worktrees per worker, leases keyed by
task and the waiting queue. Each task occupies one slot including during setup,
release and recovery. The default is three tasks per worker, including existing
members without an explicit setting. Repeat registration with `--capacity 1`
for exclusive use. Limits cannot drop below current usage. All clients sharing
a registry must upgrade together before sharing workers.

Acquire keeps the entire task on one worker. Among workers with capacity it
minimizes overlapping repositories first, then worktrees, then tasks. More
cached origins, running status and registration order break ties. For two empty
workers, A (console, pi-claw, agent-engine) goes on one; B (agent-engine,
pi-claw) and C (console) share the other. D (console, pi-claw) can overlap A.
`pool add` stays on the original worker. Branches, paths, lease tokens and cleanup
are per task. Pool Git operations lock one shared clone at a time. Processes,
ports, Docker and home directories are shared; use task-specific names.

If full, acquire waits FIFO for up to ten minutes (`--wait 30m` to change,
`--wait 0` to fail immediately). Keep that client running. Cancelling removes
the request; dead waiters are skipped when the queue advances. Active leases
never expire. For a break, keep the private token file in durable caller storage,
do not release, then look up your task in `pool list` and heartbeat with the
original token to continue on the same worker and worktrees. A paused task
still counts against capacity. Release only when done.

Only dialing the selected slot can start a stopped workspace. The pool keeps
`~/repos/<repo>` and adds a unique `~/wt/` worktree from freshly fetched
remote HEAD (for example `main` or `master`). On acquire or add, use
`--base console=release/stable` to select a branch for one requested repo;
repeat for other repos. Release checks the same override, or the current remote
default if none was given. A clean cache on the selected branch fast-forwards
when possible. Dirty or divergent caches and other branches stay untouched.
There is no background pull or automatic rebase of active worktrees. Only acquire without --token-file prints
the token. Heartbeat and release also accept `--token`, but environment input
avoids exposing the token in process arguments. State stores only a hash.

Repeat `--repo` on acquire for a cross-repo task. Use `add` with the same token to attach another repo later. The first repo stays in the top-level fields for compatibility. Use `Worktrees` for all paths and branches. Keep the original token file: `add` returns the updated lease without the token.

```sh
umask 077
d=$(mktemp -d) || exit 1
lease_file=$d/token
pcode pool acquire --task auth-change --repo console --repo main --token-file "$lease_file" || exit 1
pcode pool add --token-file "$lease_file" --task auth-change --repo pi-claw
pcode pool list
```

Stop writers in all worktrees before release. Each repository gets a separate branch. Cleanup preflights all trees before removing any. A failed setup or add keeps the slot reserved for inspection. Use one CLI version across all pool clients; older binaries do not understand multi-repo leases. It verifies workspace identity, clone, branch,
clean status (even ignored files), and HEAD published at the task branch tip
or reachable from the selected upstream branch. Release removes the worktree without force,
retains the local branch and clone, and does not stop the workspace.

**Build artifacts:** release is strict by default. Add `--clean node_modules,dist`
only if those root directories are disposable in **every** repo on the task.
Allowed names: `node_modules`, `dist`, `build`, `coverage`. No arbitrary paths.
Only ignored directories with no tracked content qualify. Root symlinks, mounts,
nested `.git`, special files and common credential names block cleanup. This
cannot identify every secret or user file: inspect before opting in. Requires
Linux mountinfo on the worker for artifact cleanup. Stop all writers first.

**Recovery:** run `pcode pool recover --task fix-menu` for a read-only lease
preview. There is no automatic expiry. For a lost token or interrupted setup or
release, verify the owner and all writers have stopped, inspect the returned
paths and preserve any work. Only then repeat with `--confirm <fingerprint>
--writers-stopped` using the preview fingerprint. This is an operator assertion,
not process detection. It requires 15 minutes without a heartbeat, an unchanged
lease and the enrolled workspace identity. All pool clients must use this build.
Recovery applies normal publication and cleanliness checks, never cleans artifacts,
and tolerates never-created checkouts during setup. Failures keep the reservation.
Never edit the state or remove lock files.

## Building from source

Go 1.26.5 (see pcode/go.mod).

```bash
cd pcode
bash build.sh
# writes pcode-plugin/bin/pcode
```

Or:

```bash
cd pcode
go test ./...
go build -o ../pcode-plugin/bin/pcode ./cmd/pcode
```

`go.mod` pins Coder's Tailscale and gVisor forks because
`workspacesdk.DialAgent` needs them and Go does not inherit `replace`
from `github.com/coder/coder/v2`.

`pcode-plugin/scripts/install-path.sh` is optional. It appends a PATH
snippet to a bashrc under `--target-root` (for example `/shared`) so
human shells can find `pcode-plugin/bin`. Claude Code puts `bin/` on
PATH while the plugin is enabled; Cursor and Codex may still need that
snippet.

## Layout

```text
pcode/            CLI source
pcode-plugin/     Claude Code, Cursor, and Codex plugin and skill
  bin/pcode         CLI binary (not in git; run bin/pcode-install)
  bin/pcode-install downloads the latest release into bin/pcode
```

## License

Apache License 2.0. Prebuilt binaries link `github.com/coder/coder/v2`
(AGPL-3.0); see NOTICE and THIRD_PARTY_LICENSES/. Trademark notes are in
TRADEMARKS.md.

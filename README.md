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

## Shared workspace pool

Start with `pcode list`, `pcode pool list`, `pcode repo list`. Trust those registries, not an old workspace name. Check `pcode version`. If missing, only after installation approval use `pcode-install --release 0.3.1` once that release exists. The installer verifies the archive checksum. Never upgrade a live pool one writer at a time: 0.2 clients can discard new state fields.

For inspection only, `pcode console read 'ls; grep -R pattern src'` uses a running worker without a development slot. An exact managed alias exports its current files including uncommitted changes. A repo name or `--ref main` fetches a snapshot. Commands run in Alpine sh with no network, Git metadata or host mounts, not in a development shell. Docker is required. For a public GitHub reference:

```sh
pcode clone https://github.com/golang/example sample
pcode sample read 'ls'
pcode remove sample
```

Remove only your temporary reference. This deletes its bare clone. For permanent aliases remove only forgets the mapping.

For development, Prajvis provides CONVERSATION_ID. Managed leases require no tokens or token files. Never override it. Reuse your existing aliases after a pause. If a repository is missing, verify its SSH origin and register it once via `pcode repo add console git@example.org:team/console.git`. Do not edit registry files. Dedicated infrastructure stays on the existing clusters aliases, outside the pool.

```sh
pcode pool acquire --repo console:be --repo console:fe --repo pi-claw:pc
pcode be exec 'pwd; git status -sb'
pcode fe put ./change.patch change.patch
pcode pool add be --repo main
```

The group waits FIFO for one worker with room. Each managed worktree consumes one slot. Acquisition waits up to 30 seconds by default. `--wait 120` and `--wait 2m` are equivalent. Use `--wait 0` for immediate failure. Never pipe acquire or release into head. Repeated repos start at the same commit. Use `--base console=release/stable` instead of the remote default when needed. Alias defaults to the repo slug. Separate acquisitions prefer the same conversation's worker but can land elsewhere. Never target a worker directly, switch branches, edit caches, create extra worktrees or use another task's paths. Commands heartbeat automatically. An idle task stays yours.

Use one writer per worktree. Give a cooperating conversation access only with `pcode pool grant be CHILD_ID`, then `pcode pool revoke be CHILD_ID` when finished. Grants allow alias use, not lease management. Revocation does not stop running commands. Only grant trusted writers: exec is a normal worker shell, not OS isolation.

Stop writers and check `git status --short --ignored`. Push each assigned branch before combining changes into one review branch per repo. Keep published source branches until release: a squash alone does not prove original commits were published. Then run `pcode pool release fe` or `pcode pool release be pc main` on its own. `pcode pool release --all` targets all managed aliases you own. Verify with `pcode pool list`. If release fails, keep the allocation, fix the reported issue and retry. Only use `--clean node_modules,dist` before aliases for disposable ignored roots you generated. Never force clean.

`pcode pool doctor` reports current state only. For an interrupted lease, preview `pcode pool recover --task TASK`. Once writers have stopped, the owning conversation can immediately run `pcode pool recover --task TASK --writers-stopped` without user approval. Check the preview scope first: older leases may cover the entire group. Normal recovery checks identity, cleanliness and publication. Fix reported problems and retry. Only if normal recovery fails, ask the user for explicit approval before force recovery. With approval, use `--force --owner-approved --confirm FINGERPRINT` in addition to `--writers-stopped`, using the current failed recovery fingerprint. This forgets the affected reservations without removing leftover files or branches. Report their paths. Never reclaim on age alone. For 0.2 leases use the legacy alias in list and keep the original token file until confirmed release.

## Standalone quickstart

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

## Standalone registry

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


### Administration and compatibility

Only enroll designated workers: `pcode pool register --workspace work-1 --capacity 5`. Default capacity is three. Unregister an idle worker with `pcode pool unregister --workspace work-1`. Worker names are arbitrary and membership is pinned to Coder IDs. `pcode repo remove console` forgets an idle mapping, not cached files. Never mix dedicated and pooled checkouts in one request.

Use the same private persistent registry directory on all callers. Access assumes trusted callers sharing a Unix account. Standalone shells must set a stable CONVERSATION_ID for alias use. For existing explicit tasks keep using `--task`, `--token-file` and the original owner for add, heartbeat and release. They count as one slot per task. Do not pipe release or discard credentials on failure. See `pcode pool --help` for exact syntax. Doctor checks local tracking refs, not publication proof. It never repairs or reclaims anything.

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

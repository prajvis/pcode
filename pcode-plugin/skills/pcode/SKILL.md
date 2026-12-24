---
name: pcode
description: Work in Coder using conversation-scoped pool aliases, read-only snapshots and dedicated workspaces. Start with pcode list, pcode pool list and pcode repo list.
---

# pcode

Use the remote workspace for code, Git and tests. Do the work yourself with exec, put and get unless the user asks for workspace AI.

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

## Standalone workspaces and administration

See `pcode --help`, `pcode pool --help`, `pcode repo --help` and the README. Ask before creating or enrolling workers. Use `pcode <alias> threads` and `pcode <alias> stop <title>` for existing workspace AI chats.

# pcode examples

## Daily work

```bash
pcode list
pcode web exec 'pwd && git status -sb'
pcode web ai --prompt-file brief.md feature
pcode web ai feature "the review comments are: …"
pcode web exec 'git diff && git status -sb'
```

Same chat name continues. A new name starts a new chat.

## Files and scripts

```bash
pcode web exec 'bash -s' < script.sh
pcode web put ./fix.patch /tmp/fix.patch
pcode web exec 'git apply /tmp/fix.patch && git diff --stat'
pcode web get build/report.txt ./report.txt
```

Do not inline files or base64 blobs into `exec`; the command is capped at 128 KiB.

## Review after the executor

```bash
pcode web exec 'git diff --stat && git diff'
pcode web exec 'git log -5 --oneline'
```

## Register / create

```bash
pcode add --alias web --workspace my-website --repo /home/coder/website
pcode web verify
pcode create --help
```

## Remove alias

Confirm with the user first. Then drop the local alias only (the Coder workspace stays):

```bash
pcode remove web
```

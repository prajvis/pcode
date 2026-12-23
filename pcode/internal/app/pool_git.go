// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/prajvis/pcode/pcode/internal/execx"
)

func (a *App) poolGit(ctx context.Context, l lease, release bool) error {
	_, err := a.poolGitPins(ctx, l, release)
	return err
}

func (a *App) poolGitPins(ctx context.Context, l lease, release bool) (map[string]string, error) {
	sess, err := a.dial(ctx, l.Workspace)
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	actions := []string{"acquire"}
	// Validate every checkout before removing any. Recheck each before removal.
	if release {
		actions = []string{"check", "release"}
	}
	pins := map[string]string{}
	for _, tree := range l.trees() {
		if tree.Pin != "" {
			pins[tree.Origin] = tree.Pin
		}
	}
	for _, action := range actions {
		for _, tree := range l.trees() {
			if tree.Pin == "" {
				tree.Pin = pins[tree.Origin]
			}
			var outBuf strings.Builder
			if err := sess.Run(ctx, gitCommand(tree, action, l.clean, l.recovering), &outBuf, a.err()); err != nil {
				return pins, fmt.Errorf("%s %s: %w", action, tree.Repo, err)
			}
			if action == "acquire" && l.Managed {
				sha := strings.TrimSpace(outBuf.String())
				if !validPin(sha) || tree.Pin != "" && sha != tree.Pin {
					return pins, fmt.Errorf("invalid checkout HEAD for %s", tree.Repo)
				}
				pins[tree.Origin] = sha
			}
		}
	}
	return pins, nil
}

func poolCommand(l checkout, action string) string {
	return gitCommand(l, action, "", false)
}
func gitCommand(l checkout, action, clean string, preparing bool) string {
	cmd := "bash -c " + execx.BashQuote(poolScript) + " pool"
	for _, arg := range []string{action, l.Repo, l.Origin, l.Path, l.Branch, l.Base, clean, fmt.Sprint(preparing), l.Pin} {
		cmd += " " + execx.BashQuote(arg)
	}
	return cmd
}

const poolScript = `
set -euo pipefail
export GIT_TERMINAL_PROMPT=0
base=/home/coder/repos/$2
origin=$3
tree=$4
branch=$5
ref=$6
clean=$7
preparing=$8
pin=$9
fail() { echo "$*" >&2; exit 1; }
# Serialize cache and worktree metadata changes, not task execution. Hold
# only one lock at a time regardless of multi-repository request order.
locks=/home/coder/.pcode-pool-locks
test ! -L "$locks" || fail 'unexpected lock symlink'
mkdir -p "$locks"
test ! -L "$locks/$2" || fail 'unexpected lock symlink'
exec 9>>"$locks/$2"
flock -x 9
for path in /home/coder/repos /home/coder/wt "$base" "$base/.git" "$tree"; do
  test ! -L "$path" || fail "unexpected symlink: $path"
done
# An interrupted multi-repo setup may not have started this clone at all.
if test "$preparing" = true && test ! -e "$tree" && test ! -e "$base"; then exit 0; fi
if test "$1" = acquire; then
  mkdir -p /home/coder/repos /home/coder/wt
  test ! -e "$tree" || fail 'worktree path exists'
  if test ! -e "$base"; then
    if test -n "$ref"; then git clone --branch "$ref" -- "$origin" "$base"
    else git clone -- "$origin" "$base"; fi
  fi
fi
cd "$base"
test -d .git && test "$(git rev-parse --show-toplevel)" = "$base" || fail 'not a pool clone'
test "$(git remote get-url --all origin)" = "$origin" || fail 'unexpected origin'
if test "$preparing" = true && test ! -e "$tree"; then
  registered=$(git worktree list --porcelain)
  if grep -Fxq "worktree $tree" <<<"$registered"; then fail 'missing registered tree'; fi
  if git show-ref --verify --quiet "refs/heads/$branch"; then :
  elif test "$?" = 1; then exit 0; else fail 'cannot inspect branch'; fi
fi
if test -n "$pin"; then
  [[ "$pin" =~ ^[0-9a-f]{40}([0-9a-f]{24})?$ ]] || fail 'invalid pin'
fi
if test -z "$ref"; then
  ref=$(git ls-remote --symref origin HEAD | awk '$1=="ref:" && $2 ~ /^refs\/heads\// && $3=="HEAD" {print substr($2,12)}')
fi
test -n "$ref" && git check-ref-format "refs/heads/$ref" || fail 'no valid default branch; specify --base repo=branch'
if test "$1" = acquire; then
  git fetch --no-tags origin "+refs/heads/$ref:refs/remotes/origin/$ref"
  tip=$(git rev-parse --verify "refs/remotes/origin/$ref^{commit}")
  if test -n "$pin"; then
    git cat-file -e "$pin^{commit}" 2>/dev/null || git fetch --no-tags origin "$pin"
    git cat-file -e "$pin^{commit}" || fail 'pinned commit unavailable'
    tip=$pin
  fi
  # Only advance a pristine pool cache. Never merge local history into task branches.
  if test "$(git rev-parse HEAD)" != "$tip"; then
    if test "$(git symbolic-ref -q HEAD)" = "refs/heads/$ref" &&
       git merge-base --is-ancestor HEAD "$tip" &&
       changes=$(git status --porcelain --ignored --untracked-files=normal --ignore-submodules=none) &&
       test -z "$changes"; then
      git merge --ff-only --no-autostash --no-overwrite-ignore "$tip" >&2
    else
      echo "Leaving $base unchanged; task uses fetched origin/$ref" >&2
    fi
  fi
  git worktree add --no-track -b "$branch" "$tree" "$tip" >&2
  git -C "$tree" rev-parse HEAD
  exit 0
fi

# A prior release may have removed this tree before another removal failed.
if test ! -e "$tree"; then
  registered=$(git worktree list --porcelain)
  if printf '%s\n' "$registered" | grep -Fxq "worktree $tree"; then fail 'missing registered tree'; fi
  head=$(git rev-parse --verify "refs/heads/$branch")
else
  test "$(git -C "$tree" rev-parse --show-toplevel)" = "$tree" || fail 'unexpected worktree'
  test "$(git -C "$tree" rev-parse --path-format=absolute --git-common-dir)" = "$base/.git" || fail 'wrong clone'
  test "$(git -C "$tree" symbolic-ref HEAD)" = "refs/heads/$branch" || fail 'branch changed'
  gitdir=$(git -C "$tree" rev-parse --absolute-git-dir)
  test ! -e "$gitdir/locked" || fail 'locked worktree'
  # Skip only explicitly named, wholly ignored, untracked root directories.
  paths=(.)
  artifacts=()
  IFS=, read -r -a dirs <<<"$clean"
  for d in "${dirs[@]}"; do
    case "$d" in node_modules|dist|build|coverage) ;; *) fail 'unsafe cleanup path';; esac
    target="$tree/$d"
    test ! -L "$target" || fail 'symlink artifact root'
    test -e "$target" || continue
    test -d "$target" && git -C "$tree" check-ignore -q -- "$d/" || fail 'not an ignored directory'
    tracked=$(git -C "$tree" ls-files -- "$d")
    committed=$(git -C "$tree" ls-tree HEAD -- "$d")
    test -z "$tracked$committed" || fail 'tracked files under artifact root'
    # Do not follow links or cross a filesystem. Refuse nested repositories,
    # credential files, special files and mounts (including bind mounts).
    test -r /proc/self/mountinfo || fail 'cannot verify mounts'
    mounts=$(awk -v p="$target" '$5==p || index($5,p"/")==1 {print $5}' /proc/self/mountinfo)
    test -z "$mounts" || fail 'mount under artifact root'
    unsafe=$(find "$target" -xdev \( -name .git -o -name '.env*' -o -name '.npmrc' -o -name '*.pem' -o -name '*.key' -o -name '.ssh' -o ! \( -type d -o -type f -o -type l \) \) -print -quit)
    test -z "$unsafe" || fail 'protected artifact contents'
    paths+=(":(exclude,top,literal)$d")
    artifacts+=("$d/")
  done
  dirty=$(git -C "$tree" status --porcelain --untracked-files=all --ignored --ignore-submodules=none -- "${paths[@]}")
  test -z "$dirty" || fail 'dirty worktree (including ignored files)'
  head=$(git -C "$tree" rev-parse HEAD)
fi
# Check the server, not potentially stale tracking refs. Retain local branches.
refs=$(git ls-remote --heads origin "refs/heads/$ref" "refs/heads/$branch")
if ! printf '%s\n' "$refs" | grep -q "^$head[[:space:]]"; then
  git fetch --no-tags origin "+refs/heads/$ref:refs/remotes/origin/$ref"
  git merge-base --is-ancestor "$head" "refs/remotes/origin/$ref" || fail 'unpublished HEAD; push your task branch first'
fi
if test "$1" = release && test -e "$tree"; then
  if (( ${#artifacts[@]} )); then
    git -C "$tree" clean -fdX -- "${artifacts[@]}"
    remaining=$(git -C "$tree" status --porcelain --untracked-files=all --ignored --ignore-submodules=none)
    test -z "$remaining" || fail 'unexpected files remain'
  fi
  git worktree remove "$tree"
fi
`

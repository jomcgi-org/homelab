#!/usr/bin/env bash
# Fast-forwards the repo root checkout (default ~/repos/homelab) to origin/main.
# The root stays clean on main (AGENTS.md), so this only ever fast-forwards.
# It skips, and says why, when the root is not on main, has tracked changes,
# or is in the middle of a merge, rebase or cherry-pick.
# repo-root-sync.timer starts it. Install with the commands in the README,
# section "Repo root sync".
set -euo pipefail

repo="${REPO_ROOT:-$HOME/repos/homelab}"
export GIT_TERMINAL_PROMPT=0

exec 9>"$(git -C "$repo" rev-parse --absolute-git-dir)/repo-root-sync.lock"
flock -n 9 || { echo "skip: another sync is running"; exit 0; }

branch="$(git -C "$repo" symbolic-ref --quiet --short HEAD || true)"
if [[ "$branch" != "main" ]]; then
  echo "skip: root is on '${branch:-detached HEAD}', not main"
  exit 0
fi

gitdir="$(git -C "$repo" rev-parse --absolute-git-dir)"
for marker in MERGE_HEAD CHERRY_PICK_HEAD REVERT_HEAD rebase-merge rebase-apply; do
  if [[ -e "$gitdir/$marker" ]]; then
    echo "skip: $marker present"
    exit 0
  fi
done

if [[ -n "$(git -C "$repo" status --porcelain --untracked-files=no)" ]]; then
  echo "skip: root has tracked changes"
  exit 0
fi

git -C "$repo" fetch --quiet origin main
before="$(git -C "$repo" rev-parse --short HEAD)"
if git -C "$repo" merge --quiet --ff-only origin/main; then
  after="$(git -C "$repo" rev-parse --short HEAD)"
  if [[ "$before" == "$after" ]]; then
    echo "up to date at $after"
  else
    echo "fast-forwarded $before -> $after"
  fi
else
  echo "skip: main has local commits and cannot fast-forward" >&2
  exit 1
fi

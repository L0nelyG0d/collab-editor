#!/usr/bin/env bash
set -euo pipefail

root=$(git rev-parse --show-toplevel)
root=$(cd "$root" && pwd -P)
baseline=$(git merge-base "${BASE_SHA:?Set BASE_SHA to the PR base or previous main commit}" HEAD)
scratch=$(mktemp -d)
scratch=$(cd "$scratch" && pwd -P)
baseline_tree="$scratch/baseline"

cleanup() {
  if [ -d "$baseline_tree" ]; then
    git -C "$root" worktree remove "$baseline_tree"
  fi
  rm -f -- "$scratch/base.json" "$scratch/head.json"
  rmdir -- "$scratch"
}
trap cleanup EXIT

git -C "$root" worktree add --detach "$baseline_tree" "$baseline"

scan() (
  cd "$1/backend"
  golangci-lint run --config "$root/.github/quality/.golangci.yml" \
    --issues-exit-code 0 --path-mode abs --output.json.path "$2" ./...
)

scan "$baseline_tree" "$scratch/base.json"
scan "$root" "$scratch/head.json"

node "$root/.github/quality/go-lint.mjs" \
  "$scratch/base.json" "$baseline_tree" "$scratch/head.json" "$root"

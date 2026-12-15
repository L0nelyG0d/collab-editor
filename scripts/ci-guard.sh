#!/usr/bin/env bash
# Refuse a manual deploy of a commit whose CI is not green (#323).
# Usage: ci-guard.sh <sha> <owner/repo> <runs.json>
# runs.json: GET /repos/<owner/repo>/actions/workflows/ci.yml/runs for that
# commit. Only push runs of ci.yml on this repository's main for exactly this
# commit count, and the newest of them must have finished with success. Fails
# closed on missing input or an answer it cannot read.
set -euo pipefail

sha="${1:-}"
repo="${2:-}"
runs="${3:-}"
if [ -z "$sha" ] || [ -z "$repo" ] || [ ! -s "$runs" ]; then
	echo "ci-guard: need the commit, the repository and the CI runs of the commit" >&2
	exit 2
fi

result="$(jq -er --arg sha "$sha" --arg repo "$repo" '
	[.workflow_runs[]
	 | select(.path == ".github/workflows/ci.yml" and .event == "push" and .head_branch == "main"
	          and .head_sha == $sha and .head_repository.full_name == $repo)]
	| if length == 0 then "missing" else max_by(.run_number) | "\(.status)/\(.conclusion)" end' "$runs")" ||
	{ echo "ci-guard: could not read the CI runs of $sha" >&2; exit 2; }

if [ "$result" != completed/success ]; then
	echo "ci-guard: CI on main for $sha is $result, not completed/success. Refusing before any AWS access. Wait for a green CI run of this commit; the Deploy workflow then starts by itself." >&2
	exit 1
fi
echo "ci-guard: CI on main is green for $sha"

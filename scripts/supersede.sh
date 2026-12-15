#!/usr/bin/env bash
# Cancels older Deploy runs that only wait for the production approval
# (#281, #291). Run by the "supersede" job of .github/workflows/deploy.yml,
# the one job whose token has actions: write; tested offline by
# scripts/test-supersede.sh against a stub gh.
#
# Needs GITHUB_REPOSITORY, GITHUB_RUN_ID and GITHUB_RUN_NUMBER (set by the
# runner) and GH_TOKEN. A run is cancelled only if all of these hold:
#   - it is a run of .github/workflows/deploy.yml in this repository, on main;
#   - its status is "waiting" (parked at an approval gate). A run that is
#     rolling out is in_progress and is never touched;
#   - it is not this run and it is older: a lower run number (a re-run keeps
#     its number, so a re-run of an old commit is still older);
#   - its commit is not the head of main;
#   - every deployment it waits for is the "production" environment;
#   - it still matches all of the above when read again right before the
#     cancel.
# Anything unexpected cancels nothing: bad input exits 2; an API error or an
# answer that does not parse is a warning and exits 0. The job is best effort:
# deploy-prod does not depend on its result, and deploy-prod's own guard
# (scripts/deploy-guard.sh) refuses a stale run.
set -euo pipefail

WORKFLOW_FILE=deploy.yml
WORKFLOW_PATH=.github/workflows/$WORKFLOW_FILE
BRANCH=main
ENVIRONMENT=production
delay="${SUPERSEDE_RETRY_DELAY:-5}"

repo="${GITHUB_REPOSITORY:-}"
own_id="${GITHUB_RUN_ID:-}"
own_number="${GITHUB_RUN_NUMBER:-}"

if ! [[ "$repo" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] ||
	! [[ "$own_id" =~ ^[1-9][0-9]*$ ]] || ! [[ "$own_number" =~ ^[1-9][0-9]*$ ]]; then
	echo "::error::supersede: need GITHUB_REPOSITORY, GITHUB_RUN_ID and GITHUB_RUN_NUMBER; nothing was cancelled" >&2
	exit 2
fi

warn() { echo "::warning::supersede: $*; nothing more is cancelled by this run. The deploy-prod guard still refuses a stale run."; }

# GET with three tries: a 5xx or a secondary rate limit is often gone a few
# seconds later. On failure gh prints the error body, which is never used.
get() {
	local try out
	for try in 1 2 3; do
		if out="$(gh api "$1")"; then
			printf '%s\n' "$out"
			return 0
		fi
		[ "$try" = 3 ] || sleep "$delay"
	done
	return 1
}

# The selection. Reads a list answer ({"workflow_runs": [...]}) and prints the
# ids of the runs that may be cancelled. Fails on anything that is not such an
# answer, so a broken answer selects nothing rather than part of it.
select_runs() {
	jq -r --argjson own_id "$own_id" --argjson own_number "$own_number" \
		--arg head "$head" --arg branch "$BRANCH" --arg path "$WORKFLOW_PATH" --arg repo "$repo" '
		if (.workflow_runs | type) != "array" then error("no workflow_runs in the answer") else . end
		| [ .workflow_runs[]
			| select(
				.status == "waiting"
				and (.id | type) == "number" and .id != $own_id
				and (.run_number | type) == "number" and .run_number < $own_number
				and (.head_sha | type) == "string" and .head_sha != $head
				and .head_branch == $branch
				and .path == $path
				and .repository.full_name == $repo)
			| .id ]
		| .[]'
}

# True if the pending deployments answer names only the production environment.
waits_for_production_only() {
	jq -e --arg env "$ENVIRONMENT" \
		'type == "array" and length > 0 and all(.[]; .environment.name == $env)' >/dev/null
}

if ! ref="$(get "repos/$repo/git/ref/heads/$BRANCH")"; then
	warn "could not read the head of $BRANCH"
	exit 0
fi
head="$(jq -r '.object.sha // empty' <<<"$ref" 2>/dev/null || true)"
if ! [[ "$head" =~ ^[0-9a-f]{40}$ ]]; then
	warn "the head of $BRANCH is not a commit SHA: '$head'"
	exit 0
fi

if ! list="$(get "repos/$repo/actions/workflows/$WORKFLOW_FILE/runs?status=waiting&per_page=100")"; then
	warn "could not list the waiting runs"
	exit 0
fi
if ! ids="$(select_runs <<<"$list")"; then
	warn "the list of waiting runs did not parse"
	exit 0
fi

cancelled=0
for id in $ids; do
	if ! pending="$(get "repos/$repo/actions/runs/$id/pending_deployments")"; then
		echo "::warning::supersede: could not read what run $id waits for; left alone"
		continue
	fi
	if ! waits_for_production_only <<<"$pending"; then
		echo "Run $id does not wait only for $ENVIRONMENT; left alone"
		continue
	fi
	# Read the run again: it may have been approved since the list.
	if ! run="$(get "repos/$repo/actions/runs/$id")" ||
		[ "$(jq '{workflow_runs: [.]}' <<<"$run" 2>/dev/null | select_runs 2>/dev/null)" != "$id" ]; then
		echo "Run $id changed since the list (or could not be read again); left alone"
		continue
	fi
	echo "Cancelling run $id: older than this run, waiting for the $ENVIRONMENT approval, and not the head of $BRANCH ($head)"
	if gh api -X POST "repos/$repo/actions/runs/$id/cancel" >/dev/null; then
		cancelled=$((cancelled + 1))
	else
		echo "::warning::supersede: could not cancel run $id"
	fi
done
echo "supersede: cancelled $cancelled run(s)"

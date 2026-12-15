#!/usr/bin/env bash
# Refuse a production deploy of a commit that is not the head of main (#281).
# Usage: deploy-guard.sh <candidate-sha> <main-head-sha>
# A run can wait days for the "production" approval; approving it after newer
# commits landed would roll prod back to an old image. Fails closed on any
# missing input.
set -euo pipefail

candidate="${1:-}"
head="${2:-}"

if [ -z "$candidate" ] || [ -z "$head" ]; then
	echo "deploy-guard: need the candidate SHA and the current head of main" >&2
	exit 2
fi

if [ "$candidate" != "$head" ]; then
	echo "deploy-guard: this run is stale. It would deploy $candidate, but main is now at $head. Refusing before any change to production. Reject or cancel this run; the run for $head carries the current image." >&2
	exit 1
fi
echo "deploy-guard: $candidate is the head of main"

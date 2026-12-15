#!/usr/bin/env bash
# Tests for scripts/deploy-eks.sh with stub cloud tools (`make
# test-deploy-eks`, step 6 of scripts/test-scripts.sh, CI job "chart"). No
# credentials, no cluster: aws, terraform, kubectl and jq are stubs that
# record their calls; helm is a stub too, except that `helm template` runs the
# real helm when one is installed (the offline render of the chart).
#
#   1. collab-prod refuses the load-test overlay (#183) by its name or its
#      loadTest flag, before any call
#   2. collab-prod refuses raised login and register limits by their values
#      (#224): an overlay without loadTest, a renamed copy of the load-test
#      overlay, loadTest: True; before any cloud call
#   3. collab-dev takes the load-test overlay, layered after values-dev.yaml
#   4. a failed migrate Job (#295, #299): no `kubectl logs` in GitHub Actions
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
real_helm="$(command -v helm || true)"

base="$(mktemp -d)"
trap 'rm -rf "$base"' EXIT

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

stubs="$base/stubs"
mkdir -p "$stubs"
for c in aws terraform kubectl jq; do
	printf '#!/bin/sh\necho "%s $*" >>"%s/calls"\n' "$c" "$base" >"$stubs/$c"
	chmod +x "$stubs/$c"
done
cat >"$stubs/helm" <<EOF
#!/bin/sh
echo "helm \$*" >>"$base/calls"
if [ "\$1" = template ] && [ -n "$real_helm" ]; then exec "$real_helm" "\$@"; fi
EOF
chmod +x "$stubs/helm"

chart="deploy/helm/collab-editor"
# deploy <namespace> <values files...>: deploy-eks.sh with the stubs; the
# output goes to $base/deploy.log.
deploy() {
	local ns="$1"
	shift
	rm -f "$base/calls"
	(cd "$ROOT" && PATH="$stubs:$PATH" CLUSTER_NAME=c ECR_REPOSITORY_URL=r RUNTIME_SECRET_ID=s \
		scripts/deploy-eks.sh 0000000 "$ns" "$@") >"$base/deploy.log" 2>&1
}
# cloud_calls: the recorded calls other than the offline `helm template`.
cloud_calls() { grep -v '^helm template ' "$base/calls" 2>/dev/null || true; }

# 1. By name or flag.
for args in "$chart/values-loadtest.yaml" "$chart/values-prod.yaml $chart/values-loadtest.yaml"; do
	# shellcheck disable=SC2086 # args holds several values files
	if deploy collab-prod $args; then fail "deploy-eks.sh deployed $args to collab-prod"; fi
	grep -q "must not be deployed to collab-prod" "$base/deploy.log" || fail "deploy-eks.sh refused $args without saying why: $(cat "$base/deploy.log")"
	[ ! -e "$base/calls" ] || fail "deploy-eks.sh called $(head -1 "$base/calls") before refusing"
done
echo "ok 1 - collab-prod refuses the load-test overlay by its name or flag"

# 2. By value (#224).
if [ -n "$real_helm" ]; then
	printf 'rateLimits:\n  loginPerIP: 99999\n' >"$base/raised.yaml"
	sed '/^loadTest:/d' "$ROOT/$chart/values-loadtest.yaml" >"$base/limits.yaml"
	printf 'loadTest: True\n' >"$base/flag.yaml"
	for f in raised.yaml limits.yaml flag.yaml; do
		if deploy collab-prod "$chart/values-prod.yaml" "$base/$f"; then fail "deploy-eks.sh deployed $f to collab-prod"; fi
		grep -q "must not be deployed to collab-prod" "$base/deploy.log" || fail "deploy-eks.sh refused $f without saying why: $(cat "$base/deploy.log")"
		[ -z "$(cloud_calls)" ] || fail "deploy-eks.sh called $(cloud_calls | head -1) before refusing $f"
	done
	echo "ok 2 - collab-prod refuses raised login and register limits by value, before any cloud call"
else
	echo "ok 2 # SKIP helm not installed"
fi

# 3. collab-dev takes the overlay, as the Deploy workflow runs it
# (DEPLOY_APP_ONLY=1: only the app namespace; an admin's run also compares
# dev's JWT_SECRET with production's (#249), which these empty stubs cannot
# answer).
DEPLOY_APP_ONLY=1 deploy collab-dev "$chart/values-dev.yaml" "$chart/values-loadtest.yaml" \
	|| fail "deploy-eks.sh refused the load-test overlay for collab-dev: $(cat "$base/deploy.log")"
grep -q -- "upgrade --install collab-editor .* -f $chart/values-dev.yaml -f $chart/values-loadtest.yaml" "$base/calls" \
	|| fail "deploy-eks.sh did not layer both values files: $(cat "$base/calls")"
echo "ok 3 - collab-dev takes the load-test overlay after its own values"

# 4. A failed migrate Job (#295, #299): in GitHub Actions deploy-eks.sh must
# not run `kubectl logs` (the Actions log is public; migrate errors name the
# database host and may quote rows). Outside CI it may print them.
fstubs="$base/failstubs"
mkdir -p "$fstubs"
for c in aws terraform kubectl jq; do cp "$stubs/$c" "$fstubs/$c"; done
printf '#!/bin/sh\necho "helm $*" >>"%s/calls"\ncase "$*" in "upgrade --install collab-editor"*) exit 1 ;; esac\n' "$base" >"$fstubs/helm"
chmod +x "$fstubs/helm"
# As the Deploy workflow runs it (DEPLOY_APP_ONLY=1): an admin's dev deploy
# first compares dev's JWT_SECRET with production's (#249), which these empty
# stubs cannot answer, so it would stop before helm.
for ci in true ""; do
	rm -f "$base/calls"
	if (cd "$ROOT" && PATH="$fstubs:$PATH" GITHUB_ACTIONS="$ci" CLUSTER_NAME=c ECR_REPOSITORY_URL=r DEPLOY_APP_ONLY=1 \
		scripts/deploy-eks.sh 0000000 collab-dev "$chart/values-dev.yaml") >"$base/deploy.log" 2>&1; then
		fail "deploy-eks.sh succeeded although helm failed"
	fi
	if [ -n "$ci" ]; then
		! grep -q 'kubectl .*logs' "$base/calls" || fail "deploy-eks.sh ran kubectl logs in GitHub Actions: $(cat "$base/calls")"
		grep -q 'kubectl -n collab-dev logs job/collab-editor-migrate' "$base/deploy.log" || fail "the CI failure output does not name the command to read the logs"
	else
		grep -q 'kubectl -n collab-dev logs job/collab-editor-migrate' "$base/calls" || fail "outside CI the migrate Job logs are not printed"
	fi
done
echo "ok 4 - deploy-eks.sh prints no migrate Job logs in GitHub Actions"

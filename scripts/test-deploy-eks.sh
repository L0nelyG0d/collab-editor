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
#   5. a failed apply of the runtime Secret (#315) prints no secret value:
#      direct route, PgBouncer route, fallback to direct; needs the real jq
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
# (DEPLOY_APP_ONLY=1: only the app namespace).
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
for ci in true ""; do
	rm -f "$base/calls"
	if (cd "$ROOT" && PATH="$fstubs:$PATH" GITHUB_ACTIONS="$ci" CLUSTER_NAME=c ECR_REPOSITORY_URL=r \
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

# 5. A failed apply of the runtime Secret (#315). kubectl then prints the whole
# patch, secret values included, on stderr; this stub does the same with
# made-up values. SECRET_FAIL_FROM: the first Secret apply that fails. 1: the
# direct URL; 2: the pooled URL, and then the fallback to the direct one too.
if command -v jq >/dev/null; then
	sstubs="$base/secretstubs"
	mkdir -p "$sstubs"
	cp "$stubs/terraform" "$sstubs/terraform"
	cat >"$sstubs/aws" <<-'STUB'
		#!/bin/sh
		case "$*" in
		*get-parameter* | *get-secret-value*) printf '%s\n' "$FAKE_RUNTIME_JSON" ;;
		esac
	STUB
	cat >"$sstubs/helm" <<-'STUB'
		#!/bin/sh
		echo "helm $*" >>"$BASE/calls"
		case "$1 $2" in
		"template pgbouncer") [ -z "$POOLED" ] || echo "kind: Deployment" ;;
		esac
	STUB
	cat >"$sstubs/kubectl" <<-'STUB'
		#!/bin/sh
		[ "$*" = "apply -f -" ] || exit 0
		echo "secret apply" >>"$BASE/calls"
		manifest="$(cat)"
		[ "$(grep -c '^secret apply' "$BASE/calls")" -ge "$SECRET_FAIL_FROM" ] || exit 0
		{
			echo "$FAKE_SERVER_ERROR error when applying patch:"
			printf '%s\n' "$manifest"
			printf '%s' "$manifest" | jq -c '{data: (.stringData | map_values(@base64))}'
			echo 'to:'
			echo 'for: "STDIN": error when patching "STDIN": refused'
		} >&2
		exit 1
	STUB
	chmod +x "$sstubs/aws" "$sstubs/helm" "$sstubs/kubectl"

	# secret_fails <namespace> <first failing apply> <pooled or ""> <server error>
	secret_fails() {
		local ns="$1" user="collab" url jwt=FAKEjwtFAKEjwt value
		[ "$ns" = collab-prod ] || user="collab_dev"
		url="postgres://$user:FAKEpwFAKEpw@db.example.internal:5432/$user?sslmode=require"
		rm -f "$base/calls"
		if (cd "$ROOT" && BASE="$base" PATH="$sstubs:$PATH" SECRET_FAIL_FROM="$2" POOLED="$3" FAKE_SERVER_ERROR="$4" \
			FAKE_RUNTIME_JSON="{\"DATABASE_URL\":\"$url\",\"JWT_SECRET\":\"$jwt\"}" GITHUB_ACTIONS=true DEPLOY_APP_ONLY=1 \
			CLUSTER_NAME=c ECR_REPOSITORY_URL=r RUNTIME_SECRET_ID=s PGBOUNCER_VALUES="$ROOT/$chart/values.yaml" \
			scripts/deploy-eks.sh 0000000 "$ns" "$chart/values-${ns#collab-}.yaml") >"$base/deploy.log" 2>&1; then
			fail "deploy-eks.sh succeeded although the runtime Secret was not applied ($*)"
		fi
		for value in FAKEpw "$jwt" "$(printf %s "$url" | base64 | tr -d '\n')" "$(printf %s "$jwt" | base64)" stringData; do
			! grep -qF -- "$value" "$base/deploy.log" || fail "deploy-eks.sh printed the runtime Secret when its apply failed ($*)"
		done
		! grep -q '^helm upgrade --install collab-editor ' "$base/calls" || fail "deploy-eks.sh went on to the app without its Secret ($*)"
	}
	for ns in collab-dev collab-prod; do
		secret_fails "$ns" 1 "" "Error from server (Forbidden):"
		[ "$(grep -c '^secret apply' "$base/calls")" = 1 ] || fail "the direct Secret apply did not stop the deploy"
		grep -q 'could not apply the runtime Secret (direct route).*Forbidden' "$base/deploy.log" || fail "the output does not name the step and the reason: $(cat "$base/deploy.log")"
		secret_fails "$ns" 2 yes "Unable to connect to the server:"
		[ "$(grep -c '^secret apply' "$base/calls")" = 3 ] || fail "the failed pooled Secret apply did not try the direct URL again"
		grep -q 'could not apply the runtime Secret (pgbouncer route)' "$base/deploy.log" || fail "the output does not name the pooled step: $(cat "$base/deploy.log")"
		grep -q 'could not put the runtime secret back on direct RDS' "$base/deploy.log" || fail "a failed fallback is silent (#244)"
	done
	echo "ok 5 - a failed apply of the runtime Secret prints no secret value"
else
	echo "ok 5 # SKIP jq not installed"
fi

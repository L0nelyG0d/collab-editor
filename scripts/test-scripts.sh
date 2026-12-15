#!/usr/bin/env bash
# Tests for the developer scripts (`make test-scripts`).
#
# Copies the Makefile, scripts/ and backend/ into a temporary directory nested
# deep enough that a PostgreSQL Unix socket inside it would pass the 103-byte
# path limit of macOS, then checks:
#   1. the Makefile builds TEST_DATABASE_URL from PGTEST_PORT
#   2. scripts/testdb.sh starts a cluster from such a deep checkout
#   3. scripts/dev.sh hands a non-default PORT to the frontend as API_PROXY_TARGET
#   4. scripts/compose-env.sh creates a private .env once and keeps it
#   5. docker-compose.yml is valid and refuses to start without the secrets
#   6. deploy-eks.sh refuses the load-test values for collab-prod (#183)
# It uses its own port (TEST_SCRIPTS_PGPORT, default 54339) and stops its
# cluster at the end; the developer cluster on 54330 is not touched.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DBPORT="${TEST_SCRIPTS_PGPORT:-54339}"
APPPORT="${TEST_SCRIPTS_APPPORT:-18321}"

base="$(mktemp -d)"
deep="$base/$(printf 'd%.0s' $(seq 1 50))/$(printf 'e%.0s' $(seq 1 50))/checkout"
mkdir -p "$deep"
cleanup() {
	PGTEST_PORT="$DBPORT" "$deep/scripts/testdb.sh" stop >/dev/null 2>&1 || true
	rm -rf "$base"
}
trap cleanup EXIT

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

cp -R "$ROOT/Makefile" "$ROOT/scripts" "$ROOT/backend" "$ROOT/docker-compose.yml" "$deep/"
sock="$deep/.pgtest/.s.PGSQL.$DBPORT"
[ "${#sock}" -gt 103 ] || fail "test directory not deep enough (${#sock} bytes)"

# 1. The test database URL follows PGTEST_PORT.
out="$(make -C "$deep" -n test-backend PGTEST_PORT="$DBPORT")"
grep -q "localhost:$DBPORT/collab" <<<"$out" || fail "make test-backend ignores PGTEST_PORT: $out"
echo "ok 1 - Makefile uses PGTEST_PORT"

# 2. The cluster starts from a deep checkout.
PGTEST_PORT="$DBPORT" "$deep/scripts/testdb.sh" start >/dev/null || fail "testdb.sh start failed in a deep checkout"
PGTEST_PORT="$DBPORT" "$deep/scripts/testdb.sh" status >/dev/null || fail "testdb.sh status says stopped"
echo "ok 2 - testdb.sh starts in a ${#deep}-byte deep checkout"

# 3. dev.sh passes PORT on to the frontend proxy. The fake frontend records
# API_PROXY_TARGET and exits, which makes dev.sh stop the backend too.
mkdir -p "$deep/frontend"
cat >"$deep/frontend/package.json" <<'EOF'
{ "name": "fake-frontend", "private": true,
  "scripts": { "dev": "node -e \"require('fs').writeFileSync('proxy-target.txt', process.env.API_PROXY_TARGET || '')\"" } }
EOF
PGTEST_PORT="$DBPORT" PORT="$APPPORT" JWT_SECRET="test-scripts-only-secret-0123456789abcdef" \
	"$deep/scripts/dev.sh" >"$base/dev.log" 2>&1 || true
got="$(cat "$deep/frontend/proxy-target.txt" 2>/dev/null || true)"
[ "$got" = "http://localhost:$APPPORT" ] || fail "dev.sh gave the frontend API_PROXY_TARGET='$got', want http://localhost:$APPPORT"
echo "ok 3 - dev.sh passes PORT=$APPPORT to the frontend proxy"

# 4. compose-env.sh: random secrets, mode 600, idempotent.
env="$deep/.env"
"$deep/scripts/compose-env.sh" >/dev/null
first="$(cat "$env")"
"$deep/scripts/compose-env.sh" >/dev/null
[ "$(cat "$env")" = "$first" ] || fail "compose-env.sh changed an existing .env"
grep -Eq '^JWT_SECRET=[0-9a-f]{64}$' "$env" || fail "no 32-byte JWT_SECRET in .env"
grep -Eq '^POSTGRES_PASSWORD=[0-9a-f]{48}$' "$env" || fail "no POSTGRES_PASSWORD in .env"
mode="$(stat -f %Lp "$env" 2>/dev/null || stat -c %a "$env")"
[ "$mode" = "600" ] || fail ".env mode is $mode, want 600"
echo "ok 4 - compose-env.sh creates a private .env once"

# 5. The compose file parses, and without the secrets it refuses to run.
if command -v docker >/dev/null && docker compose version >/dev/null 2>&1; then
	(cd "$deep" && docker compose config -q) || fail "docker compose config failed with .env"
	mv "$env" "$env.bak"
	if (cd "$deep" && docker compose config -q 2>/dev/null); then
		fail "docker compose accepted a config without JWT_SECRET and POSTGRES_PASSWORD"
	fi
	mv "$env.bak" "$env"
	echo "ok 5 - docker-compose.yml is valid and needs its secrets"
else
	echo "ok 5 # SKIP docker compose not installed"
fi

# 6. deploy-eks.sh refuses the load-test overlay for collab-prod before it
# calls any cloud tool; the tools are stubs that record their calls.
stubs="$base/stubs"
mkdir -p "$stubs"
for c in aws terraform kubectl helm jq; do
	printf '#!/bin/sh\necho "%s $*" >>"%s/calls"\n' "$c" "$base" >"$stubs/$c"
	chmod +x "$stubs/$c"
done
chart="deploy/helm/collab-editor"
for args in "$chart/values-loadtest.yaml" "$chart/values-prod.yaml $chart/values-loadtest.yaml"; do
	rm -f "$base/calls"
	# shellcheck disable=SC2086 # args holds several values files
	if (cd "$ROOT" && PATH="$stubs:$PATH" CLUSTER_NAME=c ECR_REPOSITORY_URL=r RUNTIME_SECRET_ID=s \
		scripts/deploy-eks.sh 0000000 collab-prod $args) >"$base/deploy.log" 2>&1; then
		fail "deploy-eks.sh deployed $args to collab-prod"
	fi
	grep -q "must not be deployed to collab-prod" "$base/deploy.log" || fail "deploy-eks.sh refused $args without saying why: $(cat "$base/deploy.log")"
	[ ! -e "$base/calls" ] || fail "deploy-eks.sh called $(head -1 "$base/calls") before refusing"
done
rm -f "$base/calls"
# As the Deploy workflow runs it: an admin's run also compares dev's
# JWT_SECRET with production's (#249), which these empty stubs cannot answer.
(cd "$ROOT" && PATH="$stubs:$PATH" CLUSTER_NAME=c ECR_REPOSITORY_URL=r DEPLOY_APP_ONLY=1 \
	scripts/deploy-eks.sh 0000000 collab-dev "$chart/values-dev.yaml" "$chart/values-loadtest.yaml") >"$base/deploy.log" 2>&1 \
	|| fail "deploy-eks.sh refused the load-test overlay for collab-dev: $(cat "$base/deploy.log")"
grep -q -- "-f $chart/values-dev.yaml -f $chart/values-loadtest.yaml" "$base/calls" || fail "deploy-eks.sh did not layer both values files: $(cat "$base/calls")"
echo "ok 6 - deploy-eks.sh keeps the load-test limits out of collab-prod"

# 7. A failed migrate Job (#295, #299): in GitHub Actions deploy-eks.sh must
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
echo "ok 7 - deploy-eks.sh prints no migrate Job logs in GitHub Actions"

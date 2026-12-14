#!/usr/bin/env bash
# Tests for the PgBouncer setup (#186): `make test-pgbouncer`, and CI
# (.github/workflows/pgbouncer.yml).
#
#   scripts/pgbouncer-test.sh [secret|chart|policy|backend|all]   (default all)
#   scripts/pgbouncer-test.sh image    prints the pinned image reference
#
#   secret   scripts/runtime-secret.sh: DATABASE_URL through PgBouncer,
#            DATABASE_LISTEN_URL direct, errors that never echo the URL.
#   chart    deploy/helm/pgbouncer: off by default, pool sizes per
#            environment, image pinned by digest, no secret in any rendered
#            file. Needs helm 3.8+ (or HELM="docker run ... alpine/helm").
#   policy   .github/quality/pgbouncer-trivy.rego, the Trivy ignore policy of
#            the image scan: its tests in pgbouncer-trivy_test.rego, run with
#            the pinned OPA image (docker; OPA="opa" uses a local one).
#   backend  starts the pinned PgBouncer image (docker) with the chart's
#            files/start.sh in transaction mode in front of a PostgreSQL,
#            runs the whole backend suite through it (TEST_DATABASE_URL as
#            the app's pooled DATABASE_URL; TEST_DATABASE_LISTEN_URL the
#            direct URL, for tests that need one session: LISTEN, a
#            search_path given at connect), checks that the
#            traffic went through PgBouncer and that LISTEN on the direct URL
#            receives a NOTIFY sent through PgBouncer.
#
# backend needs PGBOUNCER_TEST_UPSTREAM_URL: the direct URL of a throwaway
# database with a password, postgres://user:password@127.0.0.1:port/db
# (the password is needed even when the server trusts local connections:
# PgBouncer checks it). PgBouncer listens on 127.0.0.1:PGBOUNCER_TEST_PORT
# (default 6432). The URL and the password are never printed.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CHART="$ROOT/deploy/helm/pgbouncer"
what="${1:-all}"
read -r -a HELM_CMD <<<"${HELM:-helm}"

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

image() {
	local repo digest
	repo="$(sed -n 's/^  repository: *\([^ #]*\).*/\1/p' "$CHART/values.yaml" | head -1)"
	digest="$(sed -n 's/^  digest: *\(sha256:[0-9a-f]\{64\}\).*/\1/p' "$CHART/values.yaml" | head -1)"
	[ -n "$repo" ] && [ -n "$digest" ] || fail "no image repository and digest in $CHART/values.yaml"
	echo "$repo@$digest"
}

# OPA 1.23.2 (Docker Hub, static build), multi-arch index digest.
OPA_IMAGE="docker.io/openpolicyagent/opa:1.23.2-static@sha256:b80fa434c2b3bc6ebe218cb5d49dc4569eaf9fa2c17f49240345c87e63983de3"

test_policy() {
	local dir="$ROOT/.github/quality"
	local -a opa
	if [ -n "${OPA:-}" ]; then
		read -r -a opa <<<"$OPA"
	else
		opa=(docker run --rm -v "$dir:/policy:ro" "$OPA_IMAGE")
		dir=/policy
	fi
	"${opa[@]}" test -v "$dir/pgbouncer-trivy.rego" "$dir/pgbouncer-trivy_test.rego" ||
		fail "pgbouncer-trivy.rego: policy tests"
	echo "ok - pgbouncer-trivy.rego: reviewed findings expire, CRITICAL is never ignored"
}

test_secret() {
	local fake='postgres://collab:FAKEpw%2Bx@db.example.internal:5432/collab?sslmode=require'
	local out
	out="$(jq -n --arg u "$fake" '{DATABASE_URL: $u, JWT_SECRET: "j"}' |
		"$ROOT/scripts/runtime-secret.sh" collab-prod pgbouncer)"
	[ "$(jq -r .stringData.DATABASE_URL <<<"$out")" = \
		'postgres://collab:FAKEpw%2Bx@pgbouncer.collab-prod.svc.cluster.local:6432/collab?sslmode=disable&default_query_exec_mode=cache_describe' ] ||
		fail "pgbouncer route: DATABASE_URL does not lead to the PgBouncer Service"
	[ "$(jq -r .stringData.DATABASE_LISTEN_URL <<<"$out")" = "$fake" ] ||
		fail "pgbouncer route: DATABASE_LISTEN_URL is not the direct URL"
	[ "$(jq -r .stringData.JWT_SECRET <<<"$out")" = j ] || fail "other keys are not copied"
	[ "$(jq -r '.metadata | "\(.namespace)/\(.name)"' <<<"$out")" = collab-prod/collab-editor-runtime ] ||
		fail "wrong Secret name or namespace"
	echo "ok - runtime-secret.sh: pgbouncer route"

	out="$(jq -n --arg u "$fake" '{DATABASE_URL: $u}' | "$ROOT/scripts/runtime-secret.sh" collab-dev direct)"
	[ "$(jq -r .stringData.DATABASE_URL <<<"$out")" = "$fake" ] &&
		[ "$(jq -r .stringData.DATABASE_LISTEN_URL <<<"$out")" = "$fake" ] ||
		fail "direct route: both URLs must be the direct URL"
	echo "ok - runtime-secret.sh: direct route sets DATABASE_LISTEN_URL too"

	local bad
	for bad in 'postgres://collab:FAKEpw@db.example.internal/collab;x' 'postgres://collab@db.example.internal/collab' 'mysql://collab:FAKEpw@h/collab'; do
		if out="$(jq -n --arg u "$bad" '{DATABASE_URL: $u}' | "$ROOT/scripts/runtime-secret.sh" collab-prod pgbouncer 2>&1)"; then
			fail "runtime-secret.sh accepted a malformed DATABASE_URL"
		fi
		! grep -q FAKEpw <<<"$out" || fail "runtime-secret.sh printed the password in an error"
	done
	echo "ok - runtime-secret.sh refuses malformed URLs without printing them"
}

test_chart() {
	"${HELM_CMD[@]}" lint --strict "$CHART" >/dev/null || fail "helm lint"
	"${HELM_CMD[@]}" lint --strict "$CHART" --set enabled=true >/dev/null || fail "helm lint (enabled)"
	local env out
	for env in "" values-dev.yaml values-prod.yaml; do
		out="$("${HELM_CMD[@]}" template pgbouncer "$CHART" ${env:+-f "$CHART/$env"})"
		[ -z "$(tr -d '[:space:]' <<<"$out")" ] || fail "the chart renders objects while off (${env:-values.yaml})"
	done
	echo "ok - chart is off by default and in values-dev.yaml / values-prod.yaml"

	local img pool replicas
	img="$(image)"
	for env in prod:20:2 dev:10:1; do
		IFS=: read -r env pool replicas <<<"$env"
		out="$("${HELM_CMD[@]}" template pgbouncer "$CHART" --namespace "collab-$env" -f "$CHART/values-$env.yaml" --set enabled=true)"
		grep -A1 'name: PGBOUNCER_POOL_SIZE' <<<"$out" | grep -q "value: \"$pool\"" || fail "$env: pool size is not $pool"
		grep -q "^  replicas: $replicas\$" <<<"$out" || fail "$env: replicas is not $replicas"
		grep -q "image: \"$img\"" <<<"$out" || fail "$env: image is not pinned by digest"
		for kind in Deployment Service PodDisruptionBudget ConfigMap; do
			grep -q "^kind: $kind\$" <<<"$out" || fail "$env: no $kind"
		done
		! grep -q '^kind: Secret$' <<<"$out" || fail "$env: the chart must not create a Secret"
		! grep -Eq '^ *(value|[A-Z_]+): .*postgres(ql)?://[^:]+:[^@]+@' <<<"$out" || fail "$env: a database URL with a password in the rendered manifests"
		grep -q 'key: DATABASE_LISTEN_URL' <<<"$out" || fail "$env: the upstream is not read from the runtime Secret"
	done
	echo "ok - chart (enabled): prod 2 x 20, dev 1 x 10, pinned image, no secret in the manifests"

	if "${HELM_CMD[@]}" template pgbouncer "$CHART" --set enabled=true --set serverConnections=41 >/dev/null 2>&1; then
		fail "serverConnections that is not a multiple of replicaCount was accepted"
	fi
	if "${HELM_CMD[@]}" template pgbouncer "$CHART" --set enabled=true --set image.digest= >/dev/null 2>&1; then
		fail "an image without a digest was accepted"
	fi
	echo "ok - chart refuses an uneven pool split and an unpinned image"
}

test_backend() {
	local upstream="${PGBOUNCER_TEST_UPSTREAM_URL:?PGBOUNCER_TEST_UPSTREAM_URL is required for the backend test}"
	local port="${PGBOUNCER_TEST_PORT:-6432}"
	local name="pgbouncer-test-$$"
	local userinfo pooled
	userinfo="${upstream#*://}"
	userinfo="${userinfo%%@*}"
	pooled="postgres://$userinfo@127.0.0.1:$port/${upstream##*/}"
	pooled="${pooled%%\?*}?sslmode=disable"
	# The app's DATABASE_URL as scripts/runtime-secret.sh builds it (psql does
	# not take the pgx parameter).
	local app_url="$pooled&default_query_exec_mode=cache_describe"
	command -v psql >/dev/null || fail "psql is needed"

	docker run -d --name "$name" --network host --read-only \
		--tmpfs /run/pgbouncer:uid=70,gid=70,mode=0700 \
		-v "$CHART/files/start.sh:/opt/pgbouncer/start.sh:ro" \
		-e PGBOUNCER_UPSTREAM_URL="$upstream" -e PGBOUNCER_PORT="$port" \
		-e PGBOUNCER_POOL_SIZE=20 -e PGBOUNCER_SERVER_TLS_SSLMODE=disable \
		--entrypoint /bin/sh "$(image)" /opt/pgbouncer/start.sh >/dev/null
	# shellcheck disable=SC2064 # expand now: name is fixed
	trap "docker rm -f $name >/dev/null 2>&1 || true" EXIT
	local i
	for i in $(seq 1 30); do
		psql "$pooled" -XAtqc 'SELECT 1' >/dev/null 2>&1 && break
		[ "$i" -lt 30 ] || { docker logs "$name" 2>&1 | tail -20 >&2; fail "PgBouncer did not start"; }
		sleep 1
	done
	local admin="${pooled%/*}/pgbouncer?sslmode=disable"
	[ "$(psql "$admin" -XAtq -F' ' -c 'SHOW CONFIG' | awk '$1 == "pool_mode" {print $2}')" = transaction ] ||
		fail "PgBouncer is not in transaction mode"
	echo "ok - PgBouncer $(docker run --rm --entrypoint pgbouncer "$(image)" --version | head -1 | cut -d' ' -f2) up in transaction mode"

	(cd "$ROOT/backend" && TEST_DATABASE_URL="$app_url" TEST_DATABASE_LISTEN_URL="$upstream" go test -race -count=1 ./...) || fail "backend suite through PgBouncer"
	local xacts
	xacts="$(psql "$admin" -XAtq -F' ' -c 'SHOW STATS' | awk -v db="${upstream##*/}" 'BEGIN { sub(/\?.*/, "", db) } $1 == db {print $3}')"
	[ "${xacts:-0}" -gt 1000 ] || fail "the suite's transactions did not go through PgBouncer (${xacts:-0})"
	echo "ok - backend suite passes through PgBouncer ($xacts transactions pooled)"

	# Session connections: LISTEN on the direct URL (DATABASE_LISTEN_URL)
	# receives a NOTIFY sent by a transaction through PgBouncer.
	local got
	got="$(mktemp)"
	psql "$upstream" -Xq >"$got" 2>&1 <<-'SQL' &
		LISTEN collab_pgbouncer_test;
		SELECT pg_sleep(2);
		SELECT 'done';
	SQL
	sleep 1
	psql "$pooled" -XAtqc "NOTIFY collab_pgbouncer_test, 'through-pgbouncer'" || fail "NOTIFY through PgBouncer"
	wait $! || fail "LISTEN on the direct URL"
	grep -q 'notification "collab_pgbouncer_test" with payload "through-pgbouncer"' "$got" ||
		{ rm -f "$got"; fail "LISTEN on the direct URL did not receive the NOTIFY"; }
	rm -f "$got"
	echo "ok - LISTEN on the direct URL receives NOTIFY sent through PgBouncer"

	local pw
	pw="${userinfo#*:}"
	! docker logs "$name" 2>&1 | grep -qF "$pw" || fail "PgBouncer's log holds the password"
	echo "ok - PgBouncer's log holds no password"
}

case "$what" in
image) image ;;
secret) test_secret ;;
chart) test_chart ;;
policy) test_policy ;;
backend) test_backend ;;
all)
	test_secret
	test_chart
	test_policy
	test_backend
	;;
*) fail "usage: $0 [secret|chart|policy|backend|all|image]" ;;
esac

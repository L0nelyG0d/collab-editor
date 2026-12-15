#!/usr/bin/env bash
# Tests for the PgBouncer setup (#186): `make test-pgbouncer`, and CI
# (.github/workflows/pgbouncer.yml).
#
#   scripts/pgbouncer-test.sh [secret|deploy|chart|policy|backend|stop|all]   (default all)
#   scripts/pgbouncer-test.sh image    prints the pinned image reference
#
#   secret   scripts/runtime-secret.sh: DATABASE_URL through PgBouncer,
#            DATABASE_LISTEN_URL direct, errors that never echo the URL.
#   deploy   scripts/deploy-eks.sh with stubbed aws, helm and kubectl: when
#            the app rollout fails after the switch to PgBouncer, the
#            runtime Secret goes back to the direct URL and the app restarts.
#   chart    deploy/helm/pgbouncer: off by default, pool sizes per
#            environment, image pinned by digest, no secret in any rendered
#            file, drain timing (grace period, app connection lifetime,
#            minReadySeconds). Needs helm 3.8+ (or HELM="docker run ...
#            alpine/helm").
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
#   stop     a PgBouncer replica that stops fails no app query (#234): two
#            replicas of the pinned image, the app's pool (its pooled URL
#            from runtime-secret.sh, the DB_* variables of the app chart on
#            the PgBouncer route) under load on the first one, and the
#            chart's preStop command run in it (TestPgBouncerStopFailsNoQuery).
#            Needs helm, like chart.
#
# backend and stop need PGBOUNCER_TEST_UPSTREAM_URL: the direct URL of a throwaway
# database with a password, postgres://user:password@127.0.0.1:port/db
# (the password is needed even when the server trusts local connections:
# PgBouncer checks it). PgBouncer listens on 127.0.0.1:PGBOUNCER_TEST_PORT
# (default 6432); stop uses PGBOUNCER_TEST_STOP_PORT and the port after it
# (default 6433, 6434). The URL and the password are never printed.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CHART="$ROOT/deploy/helm/pgbouncer"
what="${1:-all}"
read -r -a HELM_CMD <<<"${HELM:-helm}"

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

number() { # name value
	case "$2" in
	'' | *[!0-9]*) fail "$1 must be a whole number" ;;
	esac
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

# Runs scripts/deploy-eks.sh for collab-prod with PgBouncer on, against
# stubs that log every call to $1/calls and keep each applied Secret as
# $1/secret.N. HELM_FAIL names a stub call that fails ("app": helm upgrade of
# collab-editor). KUBECTL_FAIL: "status" fails the app's rollout status,
# "apply-after-pool" fails every Secret apply after the pooled one (the
# fallback, #244). HELM_SIGNAL: a signal the app's helm upgrade sends to
# deploy-eks.sh, like a cancelled run (#244). Prints deploy-eks.sh's exit
# status.
run_deploy() {
	local base="$1" stubs="$1/stubs"
	mkdir -p "$stubs"
	cat >"$stubs/aws" <<-'STUB'
		#!/bin/sh
		echo "aws $*" >>"$BASE/calls"
		case "$*" in *get-secret-value*) printf '%s\n' "$FAKE_RUNTIME_JSON" ;; esac
	STUB
	cat >"$stubs/helm" <<-'STUB'
		#!/bin/sh
		echo "helm $*" >>"$BASE/calls"
		case "$1 $2 $3" in
		"template pgbouncer "*) echo "kind: Deployment" ;;
		"upgrade --install collab-editor")
			[ -z "$HELM_SIGNAL" ] || kill -"$HELM_SIGNAL" "$PPID"
			[ "$HELM_FAIL" != app ] || exit 1
			;;
		"status pgbouncer "*) exit 1 ;;
		esac
	STUB
	cat >"$stubs/kubectl" <<-'STUB'
		#!/bin/sh
		echo "kubectl $*" >>"$BASE/calls"
		case "$*" in
		"apply -f -")
			n=$(ls "$BASE" | grep -c '^secret\.' || true)
			if [ "$KUBECTL_FAIL" = apply-after-pool ] && [ "$n" -ge 2 ]; then
				cat >/dev/null
				exit 1
			fi
			cat >"$BASE/secret.$((n + 1))"
			;;
		"-n collab-prod rollout status deployment/collab-editor --timeout 5m")
			[ "$KUBECTL_FAIL" != status ] || exit 1
			;;
		esac
	STUB
	chmod +x "$stubs/aws" "$stubs/helm" "$stubs/kubectl"
	local status=0
	(cd "$ROOT" && BASE="$base" PATH="$stubs:$PATH" DEPLOY_APP_ONLY=1 CLUSTER_NAME=c \
		ECR_REPOSITORY_URL=r RUNTIME_SECRET_ID=s PGBOUNCER_VALUES="$CHART/values-prod.yaml" \
		scripts/deploy-eks.sh 0000000 collab-prod "$ROOT/deploy/helm/collab-editor/values-prod.yaml") \
		>"$base/deploy.log" 2>&1 || status=$?
	echo "$status"
}

test_deploy() {
	local fake='postgres://collab:FAKEpw@db.example.internal:5432/collab?sslmode=require'
	local base last status
	FAKE_RUNTIME_JSON="$(jq -cn --arg u "$fake" '{DATABASE_URL: $u, JWT_SECRET: "j"}')"
	export FAKE_RUNTIME_JSON

	base="$(mktemp -d)"
	status="$(HELM_FAIL='' run_deploy "$base")"
	[ "$status" = 0 ] || { cat "$base/deploy.log" >&2; rm -rf "$base"; fail "deploy-eks.sh: switch-on failed"; }
	last="$(find "$base" -name 'secret.*' | sort -V | tail -1)"
	[[ "$(jq -r .stringData.DATABASE_URL "$last")" == *pgbouncer.collab-prod.svc* ]] ||
		{ rm -rf "$base"; fail "deploy-eks.sh: switch-on does not leave DATABASE_URL on PgBouncer"; }
	rm -rf "$base"
	echo "ok - deploy-eks.sh: switch-on points DATABASE_URL at PgBouncer"

	base="$(mktemp -d)"
	status="$(HELM_FAIL=app run_deploy "$base")"
	[ "$status" != 0 ] || { rm -rf "$base"; fail "deploy-eks.sh: a failed app rollout exits 0"; }
	last="$(find "$base" -name 'secret.*' | sort -V | tail -1)"
	[ "$(jq -r .stringData.DATABASE_URL "$last")" = "$fake" ] ||
		{ rm -rf "$base"; fail "deploy-eks.sh: a failed app rollout leaves DATABASE_URL on PgBouncer (#232)"; }
	grep -q '^kubectl -n collab-prod rollout restart deployment/collab-editor$' "$base/calls" ||
		{ rm -rf "$base"; fail "deploy-eks.sh: the app is not restarted onto the direct URL (#232)"; }
	! grep -qF FAKEpw "$base/deploy.log" || { rm -rf "$base"; fail "deploy-eks.sh printed the password"; }
	rm -rf "$base"
	echo "ok - deploy-eks.sh: a failed app rollout puts DATABASE_URL back on RDS and restarts the app"

	# #244: the other ways out after the Secret points at PgBouncer.
	base="$(mktemp -d)"
	status="$(KUBECTL_FAIL=status run_deploy "$base")"
	[ "$status" != 0 ] || { rm -rf "$base"; fail "deploy-eks.sh: a failed rollout status exits 0"; }
	last="$(find "$base" -name 'secret.*' | sort -V | tail -1)"
	[ "$(jq -r .stringData.DATABASE_URL "$last")" = "$fake" ] ||
		{ rm -rf "$base"; fail "deploy-eks.sh: a failed rollout status leaves DATABASE_URL on PgBouncer"; }
	rm -rf "$base"
	echo "ok - deploy-eks.sh: a failed rollout status puts DATABASE_URL back on RDS"

	base="$(mktemp -d)"
	status="$(HELM_SIGNAL=TERM run_deploy "$base")"
	[ "$status" = 143 ] || { cat "$base/deploy.log" >&2; rm -rf "$base"; fail "deploy-eks.sh: a cancelled run exits $status, want 143"; }
	last="$(find "$base" -name 'secret.*' | sort -V | tail -1)"
	[ "$(jq -r .stringData.DATABASE_URL "$last")" = "$fake" ] ||
		{ rm -rf "$base"; fail "deploy-eks.sh: a cancelled run leaves DATABASE_URL on PgBouncer (#244)"; }
	grep -q 'runtime secret back on direct RDS' "$base/deploy.log" ||
		{ rm -rf "$base"; fail "deploy-eks.sh: a cancelled run does not say it restored the direct URL"; }
	rm -rf "$base"
	echo "ok - deploy-eks.sh: a cancelled run puts DATABASE_URL back on RDS"

	base="$(mktemp -d)"
	status="$(HELM_FAIL=app KUBECTL_FAIL=apply-after-pool run_deploy "$base")"
	[ "$status" != 0 ] || { rm -rf "$base"; fail "deploy-eks.sh: a failed fallback exits 0"; }
	grep -q 'could not put the runtime secret back on direct RDS' "$base/deploy.log" ||
		{ cat "$base/deploy.log" >&2; rm -rf "$base"; fail "deploy-eks.sh: a failed fallback is silent (#244)"; }
	! grep -q 'restarted' "$base/deploy.log" || { rm -rf "$base"; fail "deploy-eks.sh: claims a restart after a failed fallback"; }
	! grep -qF FAKEpw "$base/deploy.log" || { rm -rf "$base"; fail "deploy-eks.sh printed the password"; }
	rm -rf "$base"
	echo "ok - deploy-eks.sh: a failed fallback says DATABASE_URL may still be on PgBouncer"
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

	# #234: the app closes its connections through PgBouncer before a
	# stopping replica's drain ends, so the drain fails no query.
	local lifetime drain secs
	for env in prod dev; do
		lifetime="$("${HELM_CMD[@]}" template collab "$ROOT/deploy/helm/collab-editor" --namespace "collab-$env" \
			-f "$ROOT/deploy/helm/collab-editor/values-$env.yaml" \
			--set image.repository=example/collab --set image.tag=test --set pgbouncer.enabled=true |
			rendered_env Deployment DB_MAX_CONN_LIFETIME)"
		case "$lifetime" in
		*[0-9]s) secs="${lifetime%s}" ;;
		*[0-9]m) secs=$((${lifetime%m} * 60)) ;;
		*) fail "$env: DB_MAX_CONN_LIFETIME on the PgBouncer route is '$lifetime', want whole seconds or minutes" ;;
		esac
		number "DB_MAX_CONN_LIFETIME" "$secs"
		drain="$("${HELM_CMD[@]}" template pgbouncer "$CHART" -f "$CHART/values-$env.yaml" --set enabled=true |
			sed -n 's/.*kill -TERM 1; .*-lt \([0-9]*\) \].*kill -INT 1.*/\1/p')"
		[ -n "$drain" ] || fail "$env: the preStop hook does not drain with SIGTERM, then SIGINT"
		# Lifetime + its tenth of jitter + 5 s for the last transaction.
		[ $((secs + secs / 10 + 5)) -le "$drain" ] ||
			fail "$env: the app's connection lifetime on the PgBouncer route ($lifetime) does not end within the drain (${drain}s)"
	done
	echo "ok - the app's connections through PgBouncer close within a stopping replica's drain (#234)"
	if "${HELM_CMD[@]}" template pgbouncer "$CHART" --set enabled=true --set terminationGracePeriodSeconds=30 >/dev/null 2>&1; then
		fail "a grace period shorter than drainSeconds + 15 was accepted"
	fi
	echo "ok - chart refuses a grace period that cuts the drain short"

	# #234, PR #303 M1: a rollout stops the next old pod only once the
	# previous one has drained. The Deployment controller does not count a
	# terminating pod, so without minReadySeconds >= drainSeconds + 5 the
	# second old pod is stopped as soon as the first replacement is Ready, and
	# RDS sees two draining pools on top of the new ones.
	local minready
	for env in prod dev; do
		out="$("${HELM_CMD[@]}" template pgbouncer "$CHART" -f "$CHART/values-$env.yaml" --set enabled=true)"
		drain="$(sed -n 's/.*kill -TERM 1; .*-lt \([0-9]*\) \].*kill -INT 1.*/\1/p' <<<"$out")"
		minready="$(sed -n 's/^  minReadySeconds: \([0-9]*\)$/\1/p' <<<"$out")"
		[ -n "$minready" ] || fail "$env: the Deployment sets no minReadySeconds, so a rollout drains two pods at once"
		[ "$minready" -ge $((drain + 5)) ] ||
			fail "$env: minReadySeconds ($minready) is below drainSeconds + 5 ($((drain + 5)))"
	done
	if "${HELM_CMD[@]}" template pgbouncer "$CHART" --set enabled=true --set rollout.minReadySeconds=49 >/dev/null 2>&1; then
		fail "a minReadySeconds below drainSeconds + 5 was accepted"
	fi
	if ! "${HELM_CMD[@]}" template pgbouncer "$CHART" --set enabled=true --set rollout.minReadySeconds=50 >/dev/null 2>&1; then
		fail "minReadySeconds = drainSeconds + 5 was refused"
	fi
	echo "ok - a rollout stops the next PgBouncer pod only after the previous one has drained (minReadySeconds)"
}

# Containers started by the backend and stop tests, removed on exit.
CONTAINERS=()
cleanup() {
	[ "${#CONTAINERS[@]}" -eq 0 ] || docker rm -f "${CONTAINERS[@]}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

# Starts the pinned image with the chart's files/start.sh in transaction mode
# on 127.0.0.1:<port> in front of <upstream> and waits until <url> answers.
start_pgbouncer() { # name port upstream url
	CONTAINERS+=("$1")
	docker run -d --name "$1" --network host --read-only \
		--tmpfs /run/pgbouncer:uid=70,gid=70,mode=0700 \
		-v "$CHART/files/start.sh:/opt/pgbouncer/start.sh:ro" \
		-e PGBOUNCER_UPSTREAM_URL="$3" -e PGBOUNCER_PORT="$2" \
		-e PGBOUNCER_POOL_SIZE=20 -e PGBOUNCER_SERVER_TLS_SSLMODE=disable \
		--entrypoint /bin/sh "$(image)" /opt/pgbouncer/start.sh >/dev/null
	local i
	for i in $(seq 1 30); do
		psql "$4" -XAtqc 'SELECT 1' >/dev/null 2>&1 && return 0
		[ "$i" -lt 30 ] || { docker logs "$1" 2>&1 | tail -20 >&2; fail "PgBouncer did not start"; }
		sleep 1
	done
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

	start_pgbouncer "$name" "$port" "$upstream" "$pooled"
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

# The value of env variable $2 in the first $1 object of a rendered manifest.
rendered_env() { # kind name
	awk -v kind="$1" -v name="$2" '
		/^kind: / { in_kind = ($2 == kind) && !done }
		in_kind && $0 ~ "- name: " name "$" { getline; sub(/^ *value: */, ""); gsub(/"/, ""); print; done = 1; exit }'
}

test_stop() {
	local upstream="${PGBOUNCER_TEST_UPSTREAM_URL:?PGBOUNCER_TEST_UPSTREAM_URL is required for the stop test}"
	local port1="${PGBOUNCER_TEST_STOP_PORT:-6433}"
	local port2=$((port1 + 1))
	local name="pgbouncer-stop-$$"
	command -v psql >/dev/null || fail "psql is needed"

	# The app's pooled DATABASE_URL as scripts/runtime-secret.sh builds it,
	# with the Service replaced by the two replicas: pgx dials the first host
	# that accepts, as the Service sends new connections to ready pods only.
	local app_url service
	app_url="$(jq -n --arg u "$upstream" '{DATABASE_URL: $u}' |
		"$ROOT/scripts/runtime-secret.sh" collab-prod pgbouncer | jq -r .stringData.DATABASE_URL)"
	service='@pgbouncer.collab-prod.svc.cluster.local:6432/'
	[[ "$app_url" == *"$service"* ]] || fail "runtime-secret.sh: unexpected pooled URL"
	app_url="${app_url/"$service"/@127.0.0.1:$port1,127.0.0.1:$port2/}"
	local psql_url="${app_url%%\?*}?sslmode=disable"

	# The pool settings of the app on the PgBouncer route (prod values).
	local app_manifest var value
	local -a db_env=()
	app_manifest="$("${HELM_CMD[@]}" template collab "$ROOT/deploy/helm/collab-editor" --namespace collab-prod \
		-f "$ROOT/deploy/helm/collab-editor/values-prod.yaml" \
		--set image.repository=example/collab --set image.tag=test --set pgbouncer.enabled=true)"
	for var in DB_MAX_CONNS DB_MIN_CONNS DB_MAX_CONN_LIFETIME DB_MAX_CONN_IDLE_TIME; do
		value="$(rendered_env Deployment "$var" <<<"$app_manifest")"
		[ -n "$value" ] || fail "the app chart sets no $var"
		db_env+=("$var=$value")
	done

	# The chart's preStop command (prod values), run in the first replica as
	# the kubelet runs it in the container.
	local prestop tmp
	prestop="$("${HELM_CMD[@]}" template pgbouncer "$CHART" --namespace collab-prod -f "$CHART/values-prod.yaml" --set enabled=true |
		awk '/preStop:/ { p = 1 } p && /command:/ { sub(/^ *command: */, ""); print; exit }' | jq -r '.[2]')"
	[ -n "$prestop" ] && [ "$prestop" != null ] || fail "no preStop command in the rendered chart"
	tmp="$(mktemp -d)"
	printf '#!/usr/bin/env bash\nexec docker exec %q /bin/sh -c %q\n' "$name-1" "$prestop" >"$tmp/stop"
	chmod +x "$tmp/stop"

	start_pgbouncer "$name-1" "$port1" "$upstream" "${psql_url/127.0.0.1:$port1,127.0.0.1:$port2/127.0.0.1:$port1}"
	start_pgbouncer "$name-2" "$port2" "$upstream" "${psql_url/127.0.0.1:$port1,127.0.0.1:$port2/127.0.0.1:$port2}"
	echo "ok - two PgBouncer replicas up; app pool: ${db_env[*]}"

	local status=0
	(cd "$ROOT/backend" && env "${db_env[@]}" PGBOUNCER_TEST_STOP_URL="$app_url" PGBOUNCER_TEST_STOP="$tmp/stop" \
		go test -count=1 -v -run '^TestPgBouncerStopFailsNoQuery$' .) || status=$?
	rm -rf "$tmp"
	[ "$status" = 0 ] || fail "app queries failed while a PgBouncer replica stopped (#234)"
	[ "$(docker inspect -f '{{.State.Running}}' "$name-1")" = false ] || fail "the first replica still runs after its preStop"
	echo "ok - a PgBouncer replica that stops fails no app query"
}

case "$what" in
image) image ;;
secret) test_secret ;;
deploy) test_deploy ;;
chart) test_chart ;;
policy) test_policy ;;
backend) test_backend ;;
stop) test_stop ;;
all)
	test_secret
	test_deploy
	test_chart
	test_policy
	test_backend
	test_stop
	;;
*) fail "usage: $0 [secret|deploy|chart|policy|backend|stop|all|image]" ;;
esac

#!/usr/bin/env bash
# Offline checks of the Helm charts and of the production guard of
# scripts/deploy-eks.sh (`make test-helm`, CI workflow Helm). Needs helm; no
# cluster and no cloud account: helm only renders, and deploy-eks.sh runs with
# stub aws, terraform, kubectl and jq, and a helm wrapper that renders for
# real but only records any other helm command.
#
#   1. the app chart lints and renders for dev and prod; prod keeps the edge
#      limit of 50 / 100
#   2. the load-test edge overlay raises it outside collab-prod
#   3. the chart refuses a raised edge limit in collab-prod by its values:
#      the overlay, a renamed copy without its flag, --set, and malformed
#      values; a lower limit is allowed
#   4. deploy-eks.sh refuses the same for collab-prod before any cloud call,
#      and layers the overlay for another namespace
#   5. a load test never gets production traffic or secrets (#242): outside
#      collab-prod a route needs hosts (ingress.hosts), and every route's
#      host (ingress.hosts, obs.host) is dev.* only in collab-dev and
#      loadtest* in any other namespace, both refused by collab-prod, never
#      production's (the domain, the ALB name, #250;
#      scripts/test-chart.sh checks main's list of production hosts), and
#      deploy-eks.sh gives a namespace other than collab-dev and collab-prod
#      only its own runtime secret, on its own database and user (as pgx
#      reads the URL, query parameters included) and with a JWT_SECRET that
#      is not production's (#249)
#   6. Traefik (deploy/k8s/traefik-values.yaml, #187): 2 replicas, the PDB,
#      the resources, the topology spread, no surge pod, graceful shutdown.
#      Needs the traefik chart: TRAEFIK_CHART (a .tgz or a directory), or it
#      is pulled from https://traefik.github.io/charts. Skipped if neither
#      works, unless REQUIRE_TRAEFIK_CHART=1 (CI).
#   7. Traefik tracing (#117) is off by default (no --tracing argument);
#      with tracing.otlp.enabled=true and a sampleRate it sends OTLP/HTTP to
#      the endpoint and with the Authorization header of the Secret
#      otel-traces, both only as $(VAR) references (same chart as 6)
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
chart=deploy/helm/collab-editor
base="$(mktemp -d)"
trap 'rm -rf "$base"' EXIT

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

# The YAML document of one kind from a multi-document manifest on stdin.
doc() {
	awk -v kind="$1" '
		/^---/ { if (found) exit; buf = ""; next }
		{ buf = buf $0 "\n" }
		$0 == "kind: " kind { found = 1 }
		END { if (found) printf "%s", buf }
	'
}

render() {
	helm template collab-editor "$chart" --set image.repository=r --set image.tag=t "$@"
}

# expect_refused <message part> <helm template args...>
expect_refused() {
	local want="$1"
	shift
	if render "$@" >"$base/out" 2>&1; then
		fail "chart rendered $* (expected a refusal)"
	fi
	grep -q -- "$want" "$base/out" || fail "chart refused $* without '$want': $(cat "$base/out")"
}

# 1. Lint and render
helm lint "$chart" -n collab-dev -f "$chart/values-dev.yaml" --set image.repository=r --set image.tag=t >/dev/null
helm lint "$chart" -n collab-prod -f "$chart/values-prod.yaml" --set image.repository=r --set image.tag=t >/dev/null
render -n collab-dev -f "$chart/values-dev.yaml" >/dev/null
mw="$(render -n collab-prod -f "$chart/values-prod.yaml" | doc Middleware)"
grep -q '^    average: 50$' <<<"$mw" || fail "prod edge average is not 50: $mw"
grep -q '^    burst: 100$' <<<"$mw" || fail "prod edge burst is not 100: $mw"
echo "ok 1 - the app chart lints and renders; prod edge limit 50 / 100"

# 2. The overlay outside collab-prod, on dev's own host (dev.*)
mw="$(render -n collab-dev -f "$chart/values-dev.yaml" -f "$chart/values-loadtest-edge.yaml" | doc Middleware)"
grep -q '^    average: 2000$' <<<"$mw" || fail "overlay did not raise the average: $mw"
grep -q '^    burst: 4000$' <<<"$mw" || fail "overlay did not raise the burst: $mw"
echo "ok 2 - values-loadtest-edge.yaml raises the edge limit outside collab-prod"

# 3. The chart's own check in collab-prod
prod=(-n collab-prod -f "$chart/values-prod.yaml")
expect_refused "must not be deployed to collab-prod" "${prod[@]}" -f "$chart/values-loadtest-edge.yaml"
printf 'ingress:\n  rateLimit:\n    average: 51\n' >"$base/renamed.yaml"
expect_refused "average=51 is above the production edge limit" "${prod[@]}" -f "$base/renamed.yaml"
printf 'ingress:\n  rateLimit:\n    burst: 100000\n' >"$base/RENAMED-LT.YML"
expect_refused "burst=100000 is above the production edge limit" "${prod[@]}" -f "$base/RENAMED-LT.YML"
expect_refused "above the production edge limit" "${prod[@]}" --set ingress.rateLimit.burst=101
expect_refused "above the production edge limit" "${prod[@]}" --set ingress.enabled=false --set ingress.rateLimit.average=500
expect_refused "must be a number" "${prod[@]}" --set-string ingress.rateLimit.average=5000
expect_refused "must be a number" "${prod[@]}" --set ingress.rateLimit.average=null
expect_refused "whole number above 0" "${prod[@]}" --set ingress.rateLimit.average=0
printf 'ingress:\n  rateLimit:\n    burst: 99.5\n' >"$base/fraction.yaml"
expect_refused "whole number above 0" "${prod[@]}" -f "$base/fraction.yaml"
expect_refused "must set average and burst" "${prod[@]}" --set ingress.rateLimit=null
mw="$(render "${prod[@]}" --set ingress.rateLimit.average=10 --set ingress.rateLimit.burst=20 | doc Middleware)"
grep -q '^    average: 10$' <<<"$mw" || fail "a lower prod limit did not render: $mw"
echo "ok 3 - the chart refuses raised or malformed edge limits for collab-prod, by value"

# 4. deploy-eks.sh: refused before any cloud call; layered elsewhere
stubs="$base/stubs"
mkdir -p "$stubs"
for c in aws terraform kubectl jq; do
	printf '#!/bin/sh\necho "%s $*" >>"%s/calls"\n' "$c" "$base" >"$stubs/$c"
	chmod +x "$stubs/$c"
done
real_helm="$(command -v helm)"
cat >"$stubs/helm" <<EOF
#!/bin/sh
if [ "\$1" = template ]; then exec "$real_helm" "\$@"; fi
echo "helm \$*" >>"$base/calls"
EOF
chmod +x "$stubs/helm"
deploy() {
	rm -f "$base/calls"
	PATH="$stubs:$PATH" CLUSTER_NAME=c ECR_REPOSITORY_URL=r RUNTIME_SECRET_ID=s DEPLOY_APP_ONLY=1 \
		scripts/deploy-eks.sh 0000000 "$@" >"$base/deploy.log" 2>&1
}
cp "$chart/values-loadtest-edge.yaml" "$base/edge.yaml"
grep -v '^loadTest:' "$chart/values-loadtest-edge.yaml" >"$base/edge-unflagged.yaml"
for files in "$chart/values-loadtest-edge.yaml" \
	"$chart/values-prod.yaml $chart/values-loadtest-edge.yaml" \
	"$chart/values-prod.yaml $base/edge.yaml" \
	"$chart/values-prod.yaml $base/edge-unflagged.yaml" \
	"$chart/values-prod.yaml $base/renamed.yaml"; do
	# shellcheck disable=SC2086 # files holds several values files
	if deploy collab-prod $files; then
		fail "deploy-eks.sh deployed $files to collab-prod"
	fi
	grep -Eq "must not be deployed to collab-prod" "$base/deploy.log" \
		|| fail "deploy-eks.sh refused $files without saying why: $(cat "$base/deploy.log")"
	[ ! -e "$base/calls" ] || fail "deploy-eks.sh called $(head -1 "$base/calls") before refusing $files"
done
deploy collab-dev "$chart/values-dev.yaml" "$base/edge-unflagged.yaml" \
	|| fail "deploy-eks.sh refused the edge overlay for collab-dev: $(cat "$base/deploy.log")"
grep -q -- "-f $chart/values-dev.yaml -f $base/edge-unflagged.yaml" "$base/calls" \
	|| fail "deploy-eks.sh did not layer both values files: $(cat "$base/calls")"
deploy collab-prod || fail "deploy-eks.sh refused the default prod values: $(cat "$base/deploy.log")"
grep -q -- "--namespace collab-prod -f $chart/values-prod.yaml " "$base/calls" \
	|| fail "deploy-eks.sh did not default to values-prod.yaml: $(cat "$base/calls")"
echo "ok 4 - deploy-eks.sh keeps raised edge limits out of collab-prod before any cloud call"

# 5. Load tests stay off the production route and secret (#242)
# The documented window layers production's values, an overlay and a file
# with the namespace's own hosts, which also drops production's host-less
# /healthz rule and obs redirect (_docs/deploy.md, "Load-test window").
printf 'ingress:\n  hosts: [loadtest.collab.invalid]\n  healthCheckRoute: false\nobs:\n  redirectURL: ""\n' >"$base/lt-host.yaml"
# The same without its own hosts: production's stay in the list.
printf 'ingress:\n  healthCheckRoute: false\nobs:\n  redirectURL: ""\n' >"$base/lt-nohost.yaml"
lt=(-n collab-loadtest -f "$chart/values-prod.yaml")
for overlay in "$chart/values-loadtest-edge.yaml" "$chart/values-loadtest.yaml" "$base/edge-unflagged.yaml"; do
	expect_refused "first label must be dev or start with loadtest" "${lt[@]}" -f "$overlay" -f "$base/lt-nohost.yaml"
	expect_refused "an Ingress rule without a host" "${lt[@]}" -f "$overlay" -f "$base/lt-nohost.yaml" --set 'ingress.hosts=null'
	expect_refused "first label must be dev or start with loadtest" "${lt[@]}" -f "$overlay" -f "$base/lt-host.yaml" \
		--set 'ingress.hosts={collab.invalid}'
	expect_refused "first label must be dev or start with loadtest" "${lt[@]}" -f "$overlay" -f "$base/lt-host.yaml" \
		--set 'ingress.hosts={*.collab.invalid}'
	# dev.* is collab-dev's: a load test elsewhere does not take dev's traffic.
	expect_refused "must start with loadtest" "${lt[@]}" -f "$overlay" -f "$base/lt-host.yaml" \
		--set 'ingress.hosts={loadtest.collab.invalid,dev.collab.invalid}'
done
expect_refused "an Ingress rule without a host" -n collab-dev -f "$chart/values-dev.yaml" --set 'ingress.hosts=null'
for host in loadtest.collab.invalid LOADTEST.collab.invalid. loadtest-2.collab.invalid; do
	expect_refused "is for load tests and must not be deployed to collab-prod" \
		-n collab-prod -f "$chart/values-prod.yaml" --set-string "ingress.hosts[2]=$host"
done
ing="$(render "${lt[@]}" -f "$chart/values-loadtest-edge.yaml" -f "$base/lt-host.yaml" | doc Ingress)"
[[ "$(grep -cE '^    - (host|http):' <<<"$ing")" == 1 ]] || fail "the load-test Ingress has more than its own host: $ing"
grep -q '^    - host: "loadtest.collab.invalid"$' <<<"$ing" || fail "the load-test Ingress lacks its own host: $ing"
# #183's app-limit overlay and #187's edge overlay run in collab-dev on dev's
# own host.
for overlay in "$chart/values-loadtest.yaml" "$chart/values-loadtest-edge.yaml"; do
	ing="$(render -n collab-dev -f "$chart/values-dev.yaml" -f "$overlay" | doc Ingress)" \
		|| fail "$overlay no longer renders for collab-dev: $ing"
	grep -q '^    - host: "dev.collabeditor.com"$' <<<"$ing" || fail "$overlay in collab-dev is not on dev's host: $ing"
done
# Outside collab-prod only dev.* and loadtest.* hosts, which collab-prod
# refuses, so no other release can name a host production is served on, now
# or later (#250): the ALB name in any spelling, the domain, a wildcard; also
# with the app-limit overlay unflagged.
alb=k8s-alb-123.ap-southeast-2.elb.amazonaws.com
for ns in collab-dev collab-loadtest collab-prod-x; do
	for host in "$alb" "K8S-ALB-123.ap-southeast-2.elb.amazonaws.com" "$alb." collab.invalid "*.collab.invalid" \
		www.collab.invalid www.collabeditor.com dev "dev." "dev-x.collab.invalid" "xloadtest.collab.invalid"; do
		expect_refused "first label must be dev or start with loadtest" \
			-n "$ns" -f "$chart/values-dev.yaml" --set-string "ingress.hosts[0]=$host"
	done
done
expect_refused "first label must be dev or start with loadtest" -n collab-loadtest -f "$chart/values-prod.yaml" \
	-f "$chart/values-loadtest.yaml" -f "$base/lt-host.yaml" --set loadTest=false --set-string "ingress.hosts[0]=$alb"
expect_refused "is for other namespaces and must not be deployed to collab-prod" \
	-n collab-prod -f "$chart/values-prod.yaml" --set-string 'ingress.hosts[2]=DEV.collab.invalid'
render -n collab-dev -f "$chart/values-dev.yaml" --set 'ingress.hosts={dev.collab.invalid,DEV.collab.invalid.,loadtest.collab.invalid}' >/dev/null \
	|| fail "dev.* and loadtest* hosts no longer render for collab-dev"
render -n collab-prod-x -f "$chart/values-dev.yaml" --set 'ingress.hosts={loadtest-x.collab.invalid}' >/dev/null \
	|| fail "a loadtest* host no longer renders outside collab-prod"
render -n collab-prod -f "$chart/values-prod.yaml" >/dev/null || fail "production's own hosts no longer render for collab-prod"
# The obs redirect Ingress (#289) is a route too: obs.host follows the same
# per-host rule as ingress.hosts (red-team F1 on PR #236).
obs=(--set obs.redirectURL=https://obs.invalid/)
lt_own=("${lt[@]}" -f "$chart/values-loadtest-edge.yaml" -f "$base/lt-host.yaml" "${obs[@]}")
expect_refused "obs.host: dev.collabeditor.com: dev.\* hosts are collab-dev's" "${lt_own[@]}" \
	--set obs.host=dev.collabeditor.com
expect_refused "obs.host: www.collabeditor.com: outside collab-prod" "${lt_own[@]}" --set obs.host=www.collabeditor.com
expect_refused "obs.host: www.collabeditor.com: outside collab-prod" -n collab-dev -f "$chart/values-dev.yaml" \
	"${obs[@]}" --set obs.host=www.collabeditor.com
expect_refused "obs.host: LoadTest.collabeditor.com is for load tests and must not be deployed to collab-prod" \
	-n collab-prod -f "$chart/values-prod.yaml" --set obs.host=LoadTest.collabeditor.com
expect_refused "obs.host: DEV.collabeditor.com. is for other namespaces and must not be deployed to collab-prod" \
	-n collab-prod -f "$chart/values-prod.yaml" --set obs.host=DEV.collabeditor.com.
ing="$(render "${lt_own[@]}" --set obs.host=loadtest-obs.collab.invalid)" \
	|| fail "a loadtest* obs.host no longer renders outside collab-prod: $ing"
grep -q '^    - host: "loadtest-obs.collab.invalid"$' <<<"$ing" || fail "the loadtest* obs Ingress lacks its host: $ing"
ing="$(render -n collab-prod -f "$chart/values-prod.yaml")" || fail "production's obs host no longer renders: $ing"
grep -q '^    - host: "obs.collabeditor.com"$' <<<"$ing" || fail "production's obs Ingress is not on obs.collabeditor.com: $ing"

# deploy-eks.sh: refused before any cloud call without a load-test host or a
# secret of the namespace's own; never the production secret or database.
lt_files=("$chart/values-prod.yaml" "$chart/values-loadtest-edge.yaml")
if deploy collab-loadtest "${lt_files[@]}" "$base/lt-nohost.yaml"; then
	fail "deploy-eks.sh deployed the overlay to collab-loadtest on production's hosts"
fi
grep -q "first label must be dev or start with loadtest" "$base/deploy.log" || fail "prod hosts: refused without saying why: $(cat "$base/deploy.log")"
[ ! -e "$base/calls" ] || fail "prod hosts: deploy-eks.sh called $(head -1 "$base/calls") before refusing"
if deploy collab-loadtest "${lt_files[@]}" "$base/lt-host.yaml"; then
	fail "deploy-eks.sh deployed to collab-loadtest without a runtime secret of its own"
fi
grep -q "NAMESPACE_RUNTIME_SECRET_ID" "$base/deploy.log" || fail "no secret: refused without saying why: $(cat "$base/deploy.log")"
[ ! -e "$base/calls" ] || fail "no secret: deploy-eks.sh called $(head -1 "$base/calls") before refusing"
if NAMESPACE_RUNTIME_SECRET_ID=s deploy collab-loadtest "${lt_files[@]}" "$base/lt-host.yaml"; then
	fail "deploy-eks.sh deployed to collab-loadtest with the production secret id"
fi
grep -q "is the production runtime secret" "$base/deploy.log" || fail "prod secret id: refused without saying why: $(cat "$base/deploy.log")"
[ ! -e "$base/calls" ] || fail "prod secret id: deploy-eks.sh called $(head -1 "$base/calls") before refusing"
printf 'loadTest: false\ningress:\n  hosts: [%s]\n  healthCheckRoute: false\nobs:\n  redirectURL: ""\n' "$alb" >"$base/alb-host.yaml"
if NAMESPACE_RUNTIME_SECRET_ID=lt-secret deploy collab-loadtest "$chart/values-prod.yaml" "$chart/values-loadtest.yaml" "$base/alb-host.yaml"; then
	fail "deploy-eks.sh deployed collab-loadtest on production's ALB host"
fi
grep -q "first label must be dev or start with loadtest" "$base/deploy.log" || fail "ALB host: refused without saying why: $(cat "$base/deploy.log")"
[ ! -e "$base/calls" ] || fail "ALB host: deploy-eks.sh called $(head -1 "$base/calls") before refusing"
# The documented window sets no RUNTIME_SECRET_ID, so the name is what
# catches production's secret there (#249).
for id in collab-editor-prod/runtime \
	arn:aws:secretsmanager:ap-southeast-2:000000000000:secret:collab-editor-prod/runtime-AbCdEf; do
	if PATH="$stubs:$PATH" CLUSTER_NAME=c ECR_REPOSITORY_URL=r DEPLOY_APP_ONLY=1 NAMESPACE_RUNTIME_SECRET_ID="$id" \
		scripts/deploy-eks.sh 0000000 collab-loadtest "${lt_files[@]}" "$base/lt-host.yaml" >"$base/deploy.log" 2>&1; then
		fail "deploy-eks.sh deployed to collab-loadtest with the production secret $id"
	fi
	grep -q "is the production runtime secret" "$base/deploy.log" || fail "prod secret $id: refused without saying why: $(cat "$base/deploy.log")"
	[ ! -e "$base/calls" ] || fail "prod secret $id: deploy-eks.sh called $(head -1 "$base/calls") before refusing"
done

# The secret's content: aws prints a runtime JSON, jq is real, kubectl keeps
# what it is given.
sstubs="$base/sstubs"
mkdir -p "$sstubs"
cp "$stubs/terraform" "$stubs/helm" "$sstubs/"
# The production secret (id s) and the dev parameter have their own JSON.
printf '#!/bin/sh\necho "aws $*" >>"%s/calls"\ncase "$*" in *"--secret-id s "*) cat "%s/prod.json" ;; *get-secret-value*) cat "%s/runtime.json" ;; *get-parameter*) cat "%s/dev.json" ;; esac\n' \
	"$base" "$base" "$base" "$base" >"$sstubs/aws"
printf '#!/bin/sh\necho "kubectl $*" >>"%s/calls"\ncase "$*" in *apply*) cat >>"%s/applied" ;; esac\n' \
	"$base" "$base" >"$sstubs/kubectl"
chmod +x "$sstubs/aws" "$sstubs/kubectl"
sdeploy() {
	rm -f "$base/calls" "$base/applied"
	PATH="$sstubs:$PATH" CLUSTER_NAME=c ECR_REPOSITORY_URL=r RUNTIME_SECRET_ID=s DEPLOY_APP_ONLY=1 \
		NAMESPACE_RUNTIME_SECRET_ID=lt-secret scripts/deploy-eks.sh 0000000 "$@" >"$base/deploy.log" 2>&1
}
prod_jwt="prod-jwt-0123456789abcdef0123456789abcdef"
lt_jwt="loadtest-jwt-0123456789abcdef0123456789ab"
printf '{"DATABASE_URL":"postgres://collab:prodpw@db.invalid:5432/collab?sslmode=require","JWT_SECRET":"%s"}' \
	"$prod_jwt" >"$base/prod.json"
# expect_secret_refused <what> <message part> <deploy-eks.sh args...>: the
# runtime secret is refused before anything is applied, and the log holds no
# secret value.
expect_secret_refused() {
	local what="$1" want="$2"
	shift 2
	if sdeploy "$@"; then fail "deploy-eks.sh deployed $* with $what"; fi
	grep -q -- "$want" "$base/deploy.log" || fail "$what: refused without '$want': $(cat "$base/deploy.log")"
	[ ! -e "$base/applied" ] || fail "$what: deploy-eks.sh applied the runtime secret"
	if grep -q "helm upgrade" "$base/calls"; then fail "$what: deploy-eks.sh ran helm upgrade"; fi
	if grep -Eq "$prod_jwt|$lt_jwt|prodpw|ltpw" "$base/deploy.log"; then fail "$what: deploy-eks.sh printed a secret value"; fi
}
own_url="postgres://collab_loadtest:ltpw@db.invalid:5432/collab_loadtest"
# The production database, by the path and user or by a query parameter that
# pgx applies over them (#249); refused too: anything this check cannot read
# the way pgx does (another scheme, encoded keys, a fragment, no user).
for url in "postgres://collab:prodpw@db.invalid:5432/collab?sslmode=require" \
	"$own_url?sslmode=require&dbname=collab&user=collab&password=prodpw" \
	"$own_url?dbname=collab" "$own_url?database=collab" "$own_url?user=collab" \
	"$own_url?sslmode=require&password=prodpw" "$own_url?host=other.invalid" "$own_url?port=5433" \
	"$own_url?service=prod" "$own_url?options=-c%20search_path%3Dpublic" "$own_url?db%6eame=collab" \
	"$own_url?sslmode=require#x" "postgres://collab_loadtest:ltpw@db.invalid:5432/collab" \
	"postgres://collab:prodpw@db.invalid:5432/collab_loadtest" "postgres://db.invalid:5432/collab_loadtest" \
	"postgres://collab_loadtest:ltpw@x@db.invalid/collab_loadtest" "$own_url/x" \
	"postgresql://collab:prodpw@db.invalid:5432/collab" "host=db.invalid dbname=collab user=collab"; do
	printf '{"DATABASE_URL":"%s","JWT_SECRET":"%s"}' "$url" "$lt_jwt" >"$base/runtime.json"
	expect_secret_refused "DATABASE_URL $url" "DATABASE_URL does not point to collab_loadtest" \
		collab-loadtest "${lt_files[@]}" "$base/lt-host.yaml"
done
# Production's JWT_SECRET in the namespace's own secret: its cookies would be
# production sessions (#249). Also refused: no JWT_SECRET at all.
printf '{"DATABASE_URL":"%s?sslmode=require","JWT_SECRET":"%s"}' "$own_url" "$prod_jwt" >"$base/runtime.json"
expect_secret_refused "production's JWT_SECRET" "has production's JWT_SECRET" \
	collab-loadtest "${lt_files[@]}" "$base/lt-host.yaml"
printf '{"DATABASE_URL":"%s?sslmode=require"}' "$own_url" >"$base/runtime.json"
expect_secret_refused "no JWT_SECRET" "JWT_SECRET" collab-loadtest "${lt_files[@]}" "$base/lt-host.yaml"
# collab-dev deployed by an admin: the same JWT check against production's.
# CI's dev role cannot read production's secret; dev's JWT_SECRET is
# Terraform's own random_password.jwt_dev.
printf '{"DATABASE_URL":"postgres://collab_dev:devpw@db.invalid:5432/collab_dev?sslmode=require","JWT_SECRET":"%s"}' \
	"$prod_jwt" >"$base/dev.json"
rm -f "$base/calls" "$base/applied"
if PATH="$sstubs:$PATH" CLUSTER_NAME=c ECR_REPOSITORY_URL=r RUNTIME_SECRET_ID=s \
	scripts/deploy-eks.sh 0000000 collab-dev "$chart/values-dev.yaml" </dev/null >"$base/deploy.log" 2>&1; then
	fail "deploy-eks.sh deployed collab-dev with production's JWT_SECRET"
fi
grep -q "has production's JWT_SECRET" "$base/deploy.log" || fail "dev, prod JWT: refused without saying why: $(cat "$base/deploy.log")"
[ ! -e "$base/applied" ] || fail "dev, prod JWT: deploy-eks.sh applied something: $(cat "$base/applied")"
dev_jwt="dev-jwt-0123456789abcdef0123456789abcdef0"
printf '{"DATABASE_URL":"postgres://collab_dev:devpw@db.invalid:5432/collab_dev?sslmode=require","JWT_SECRET":"%s"}' \
	"$dev_jwt" >"$base/dev.json"
rm -f "$base/calls" "$base/applied"
PATH="$sstubs:$PATH" CLUSTER_NAME=c ECR_REPOSITORY_URL=r RUNTIME_SECRET_ID=s \
	scripts/deploy-eks.sh 0000000 collab-dev "$chart/values-dev.yaml" </dev/null >"$base/deploy.log" 2>&1 \
	|| fail "deploy-eks.sh refused collab-dev with its own JWT_SECRET: $(cat "$base/deploy.log")"
grep -q -- "--secret-id s " "$base/calls" || fail "an admin's dev deploy did not compare with production's JWT_SECRET"
grep -q "$dev_jwt" "$base/applied" || fail "dev's own secret was not the one applied"
if grep -Eq "$prod_jwt|$dev_jwt|prodpw|devpw" "$base/deploy.log"; then fail "deploy-eks.sh printed a secret value"; fi
# The Deploy workflow (DEPLOY_APP_ONLY=1, RUNTIME_SECRET_ID set) deploys dev
# with a role that may read only the dev parameter: it must not ask for
# production's secret.
rm -f "$base/calls" "$base/applied"
PATH="$sstubs:$PATH" CLUSTER_NAME=c ECR_REPOSITORY_URL=r RUNTIME_SECRET_ID=s DEPLOY_APP_ONLY=1 \
	scripts/deploy-eks.sh 0000000 collab-dev "$chart/values-dev.yaml" >"$base/deploy.log" 2>&1 \
	|| fail "the Deploy workflow's dev deploy was refused: $(cat "$base/deploy.log")"
if grep -q -- "--secret-id s " "$base/calls"; then fail "the Deploy workflow's dev deploy read production's secret"; fi

printf '{"DATABASE_URL":"%s?sslmode=require&connect_timeout=5&pool_max_conns=10","JWT_SECRET":"%s"}' \
	"$own_url" "$lt_jwt" >"$base/runtime.json"
sdeploy collab-loadtest "${lt_files[@]}" "$base/lt-host.yaml" \
	|| fail "deploy-eks.sh refused collab-loadtest with its own host and secret: $(cat "$base/deploy.log")"
grep -q -- "--secret-id lt-secret " "$base/calls" || fail "deploy-eks.sh did not read the namespace's own secret: $(cat "$base/calls")"
grep -q -- "--secret-id s " "$base/calls" || fail "deploy-eks.sh did not compare with production's JWT_SECRET"
grep -q '"namespace": "collab-loadtest"' "$base/applied" || fail "the runtime secret was not applied in collab-loadtest: $(cat "$base/applied")"
grep -q "$lt_jwt" "$base/applied" || fail "the namespace's own secret was not the one applied"
if grep -Eq "$prod_jwt|prodpw" "$base/applied"; then fail "deploy-eks.sh applied production's secret in collab-loadtest"; fi
if grep -Eq "$prod_jwt|$lt_jwt|prodpw|ltpw" "$base/deploy.log"; then fail "deploy-eks.sh printed a secret value"; fi
grep -q -- "-f $base/lt-host.yaml" "$base/calls" || fail "deploy-eks.sh did not layer the host file: $(cat "$base/calls")"
echo "ok 5 - a load test needs its own loadtest.* host and runtime secret, never production's"

# 6. Traefik
traefik_version="$(sed -n 's/^traefik_chart_version="\(.*\)"$/\1/p' scripts/deploy-eks.sh)"
traefik_chart="${TRAEFIK_CHART:-}"
if [ -z "$traefik_chart" ] \
	&& helm pull traefik --repo https://traefik.github.io/charts --version "$traefik_version" -d "$base" >/dev/null 2>&1; then
	traefik_chart="$base/traefik-$traefik_version.tgz"
fi
if [ -z "$traefik_chart" ]; then
	[ "${REQUIRE_TRAEFIK_CHART:-0}" != "1" ] || fail "traefik chart $traefik_version could not be pulled"
	echo "ok 6 # SKIP traefik chart $traefik_version not available (set TRAEFIK_CHART)"
	exit 0
fi
helm template traefik "$traefik_chart" -n traefik -f deploy/k8s/traefik-values.yaml >"$base/traefik.yaml"
dep="$(doc Deployment <"$base/traefik.yaml")"
pdb="$(doc PodDisruptionBudget <"$base/traefik.yaml")"
for want in '^  replicas: 2$' '^      maxSurge: 0$' '^      maxUnavailable: 1$' \
	'^      terminationGracePeriodSeconds: 60$' \
	'^            cpu: "*100m"*$' '^            memory: "*256Mi"*$' '^            memory: "*768Mi"*$' \
	'topologyKey: kubernetes.io/hostname' 'whenUnsatisfiable: ScheduleAnyway' \
	'--entryPoints.web.transport.lifeCycle.requestAcceptGraceTimeout=5s' \
	'--entryPoints.web.transport.lifeCycle.graceTimeOut=30s' \
	'--entryPoints.web.transport.respondingTimeouts.readTimeout=0'; do
	grep -Eq -- "$want" <<<"$dep" || fail "traefik Deployment lacks $want"
done
grep -q '^  maxUnavailable: 1$' <<<"$pdb" || fail "traefik PodDisruptionBudget missing or not maxUnavailable 1: $pdb"
echo "ok 6 - traefik $traefik_version renders 2 replicas, the PDB, the resources and graceful shutdown"

# 7. Traefik tracing (#117)
! grep -q -- '--tracing' <<<"$dep" || fail "traefik renders tracing arguments while tracing.otlp.enabled is false: $(grep -- '--tracing' <<<"$dep")"
for var in OTLP_TRACES_ENDPOINT OTLP_TRACES_AUTHORIZATION; do
	grep -A5 -- "- name: $var\$" <<<"$dep" | grep -q 'name: otel-traces' || fail "traefik does not read $var from the Secret otel-traces"
	grep -A5 -- "- name: $var\$" <<<"$dep" | grep -q 'optional: true' || fail "traefik's $var is not optional: Traefik would not start without the Secret"
done
helm template traefik "$traefik_chart" -n traefik -f deploy/k8s/traefik-values.yaml \
	--set tracing.otlp.enabled=true --set-json tracing.sampleRate=0.05 >"$base/traefik-tracing.yaml"
dep="$(doc Deployment <"$base/traefik-tracing.yaml")"
for want in '--tracing.otlp=true' '--tracing.otlp.http=true' \
	'--tracing.otlp.http.endpoint=$(OTLP_TRACES_ENDPOINT)/v1/traces' \
	'--tracing.otlp.http.headers.Authorization=$(OTLP_TRACES_AUTHORIZATION)' \
	'--tracing.sampleRate=0.05'; do
	grep -qF -- "$want" <<<"$dep" || fail "traefik with tracing on lacks $want: $(grep -- '--tracing' <<<"$dep")"
done
! grep -qiE 'grafana\.net|Basic ' "$base/traefik-tracing.yaml" || fail "traefik renders an endpoint or token as a literal"
echo "ok 7 - traefik tracing is off by default; on, it sends OTLP with the Secret's endpoint and token"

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
#      collab-prod a route needs a host, a load test (loadTest: true or a
#      raised edge limit) a loadtest.* host that collab-prod refuses, and
#      deploy-eks.sh gives a namespace other than collab-dev and collab-prod
#      only its own runtime secret, on its own database
#   6. Traefik (deploy/k8s/traefik-values.yaml, #187): 2 replicas, the PDB,
#      the resources, the topology spread, no surge pod, graceful shutdown.
#      Needs the traefik chart: TRAEFIK_CHART (a .tgz or a directory), or it
#      is pulled from https://traefik.github.io/charts. Skipped if neither
#      works, unless REQUIRE_TRAEFIK_CHART=1 (CI).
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
helm lint "$chart" --set image.repository=r --set image.tag=t >/dev/null
helm lint "$chart" -f "$chart/values-prod.yaml" --set image.repository=r --set image.tag=t >/dev/null
render -n collab-dev -f "$chart/values-dev.yaml" >/dev/null
mw="$(render -n collab-prod -f "$chart/values-prod.yaml" | doc Middleware)"
grep -q '^    average: 50$' <<<"$mw" || fail "prod edge average is not 50: $mw"
grep -q '^    burst: 100$' <<<"$mw" || fail "prod edge burst is not 100: $mw"
echo "ok 1 - the app chart lints and renders; prod edge limit 50 / 100"

# 2. The overlay outside collab-prod (dev has no route by default, so turn it
# on, with a load-test host of its own: #242)
mw="$(render -n collab-dev -f "$chart/values-dev.yaml" -f "$chart/values-loadtest-edge.yaml" \
	--set ingress.enabled=true --set ingress.host=loadtest.collab.invalid | doc Middleware)"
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
lt=(-n collab-loadtest -f "$chart/values-prod.yaml")
for overlay in "$chart/values-loadtest-edge.yaml" "$chart/values-loadtest.yaml" "$base/edge-unflagged.yaml"; do
	expect_refused "needs its own host" "${lt[@]}" -f "$overlay"
	expect_refused "must start with loadtest" "${lt[@]}" -f "$overlay" --set ingress.host=collab.invalid
	expect_refused "must start with loadtest" "${lt[@]}" -f "$overlay" --set 'ingress.host=*.collab.invalid'
done
expect_refused "needs its own host" -n collab-dev -f "$chart/values-dev.yaml" --set ingress.enabled=true
expect_refused "is for load tests and must not be deployed to collab-prod" \
	-n collab-prod -f "$chart/values-prod.yaml" --set ingress.host=loadtest.collab.invalid
ing="$(render "${lt[@]}" -f "$chart/values-loadtest-edge.yaml" --set ingress.host=loadtest.collab.invalid | doc Ingress)"
grep -q '^      host: "loadtest.collab.invalid"$' <<<"$ing" || fail "the load-test Ingress lacks its own host: $ing"
render -n collab-dev -f "$chart/values-dev.yaml" -f "$chart/values-loadtest.yaml" >/dev/null \
	|| fail "the app-limit overlay without a route no longer renders for collab-dev"
render -n collab-prod -f "$chart/values-prod.yaml" --set ingress.host=collab.invalid >/dev/null \
	|| fail "a production host no longer renders for collab-prod"

# deploy-eks.sh: refused before any cloud call without a load-test host or a
# secret of the namespace's own; never the production secret or database.
printf 'ingress:\n  host: loadtest.collab.invalid\n' >"$base/lt-host.yaml"
lt_files=("$chart/values-prod.yaml" "$chart/values-loadtest-edge.yaml")
if deploy collab-loadtest "${lt_files[@]}"; then
	fail "deploy-eks.sh deployed the overlay to collab-loadtest without a host"
fi
grep -q "needs its own host" "$base/deploy.log" || fail "no host: refused without saying why: $(cat "$base/deploy.log")"
[ ! -e "$base/calls" ] || fail "no host: deploy-eks.sh called $(head -1 "$base/calls") before refusing"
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

# The secret's content: aws prints a runtime JSON, jq is real, kubectl keeps
# what it is given.
sstubs="$base/sstubs"
mkdir -p "$sstubs"
cp "$stubs/terraform" "$stubs/helm" "$sstubs/"
printf '#!/bin/sh\necho "aws $*" >>"%s/calls"\ncase "$*" in *get-secret-value*) cat "%s/runtime.json" ;; esac\n' \
	"$base" "$base" >"$sstubs/aws"
printf '#!/bin/sh\necho "kubectl $*" >>"%s/calls"\ncase "$*" in *apply*) cat >>"%s/applied" ;; esac\n' \
	"$base" "$base" >"$sstubs/kubectl"
chmod +x "$sstubs/aws" "$sstubs/kubectl"
sdeploy() {
	rm -f "$base/calls" "$base/applied"
	PATH="$sstubs:$PATH" CLUSTER_NAME=c ECR_REPOSITORY_URL=r RUNTIME_SECRET_ID=s DEPLOY_APP_ONLY=1 \
		NAMESPACE_RUNTIME_SECRET_ID=lt-secret scripts/deploy-eks.sh 0000000 "$@" >"$base/deploy.log" 2>&1
}
printf '{"DATABASE_URL":"postgres://collab:pw@db.invalid:5432/collab?sslmode=require","JWT_SECRET":"x"}' >"$base/runtime.json"
if sdeploy collab-loadtest "${lt_files[@]}" "$base/lt-host.yaml"; then
	fail "deploy-eks.sh deployed to collab-loadtest on the production database"
fi
grep -q "DATABASE_URL does not point to collab_loadtest" "$base/deploy.log" \
	|| fail "prod database: refused without saying why: $(cat "$base/deploy.log")"
[ ! -e "$base/applied" ] || fail "prod database: deploy-eks.sh applied the runtime secret"
if grep -q "helm upgrade" "$base/calls"; then fail "prod database: deploy-eks.sh ran helm upgrade"; fi
printf '{"DATABASE_URL":"postgres://collab_loadtest:pw@db.invalid:5432/collab_loadtest?sslmode=require","JWT_SECRET":"x"}' >"$base/runtime.json"
sdeploy collab-loadtest "${lt_files[@]}" "$base/lt-host.yaml" \
	|| fail "deploy-eks.sh refused collab-loadtest with its own host and secret: $(cat "$base/deploy.log")"
grep -q -- "--secret-id lt-secret " "$base/calls" || fail "deploy-eks.sh did not read the namespace's own secret: $(cat "$base/calls")"
if grep -q -- "--secret-id s " "$base/calls"; then fail "deploy-eks.sh read the production secret for collab-loadtest"; fi
grep -q '"namespace": "collab-loadtest"' "$base/applied" || fail "the runtime secret was not applied in collab-loadtest: $(cat "$base/applied")"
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

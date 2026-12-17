#!/usr/bin/env bash
# Tests for the app Helm chart (`make test-chart`, CI job "chart"). Needs helm.
#
#   1. prod sends Strict-Transport-Security from the edge (#277): a Traefik
#      headers Middleware with a one-year max-age and forceSTSHeader (TLS ends
#      at the ALB, so Traefik sees plain HTTP), referenced by the Ingress, and
#      first in every Ingress's chain (#284), so the rate limit's own 429 and
#      the obs redirect carry it too
#   2. includeSubDomains is on (every subdomain is HTTPS only, #289); preload
#      stays off
#   3. ingress.hsts.enabled=false removes the Middleware and its reference
#   4. a release outside collab-prod cannot take production's traffic (#250):
#      no Ingress without a host, no production host (collabeditor.com, api.,
#      obs.), no ALB DNS name (*.elb.amazonaws.com) and no wildcard host
#   5. prod serves collabeditor.com and api.collabeditor.com, and /healthz for
#      any Host (the ALB health check sends the node IP)
#   6. dev serves dev.collabeditor.com only, with HSTS (#289), first in the
#      chain (#284)
#   7. obs.collabeditor.com redirects (302) to obs.redirectURL in prod only,
#      and nothing renders while the URL is empty
#   8. a pre-install/pre-upgrade hook Job runs `migrate` on the direct RDS URL
#      with the Deployment's image and security context (#295);
#      migrate.enabled=false removes it
#   9. the login and register limits (#183): in collab-prod no count above
#      production's and no window shorter than 15m, whatever sets them (an
#      overlay without loadTest, --set, a renamed load-test file), so the
#      check is on the values, not on the overlay's name or flag (#224);
#      dev with the load-test overlay renders its raised limits
#  10. helm lint passes for dev, prod and dev + the load-test overlay
#  11. every release served through the ALB (HTTPS) sets COOKIE_SECURE=true,
#      dev included and whatever appEnv says (#294); the chart refuses
#      cookieSecure: false for a release with an Ingress or in collab-prod
#  12. every container (the app and the migrate Job, prod and dev) has a CPU and
#      a memory request and limit (#11 criterion 7, #319)
#  13. the app Ingress compresses responses at the edge (#341, §3.3): a
#      Traefik compress Middleware with Brotli and gzip, in prod and dev,
#      after HSTS (still first, #284); the obs Ingress keeps its own chain;
#      ingress.compress.enabled=false removes the Middleware and its
#      reference, and an empty or unknown encoding is refused
#  14. tracing (#117) is on in prod (#381) and off in dev: no OTEL_* variable;
#      tracing.enabled=true reads the endpoint and the Authorization header
#      only from the Secret (secretKeyRef), never a literal value
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
chart="$ROOT/deploy/helm/collab-editor"

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

render() {
	helm template collab "$chart" --namespace collab-prod -f "$chart/values-prod.yaml" \
		--set image.repository=example/collab --set image.tag=test "$@"
}

# hsts_first <namespace> <rendered>: every Ingress lists the HSTS middleware
# first (#284). Traefik runs router.middlewares in order, and the rate limit
# (429) and the obs redirect answer without calling the next middleware, so a
# headers middleware after them never sees their responses.
hsts_first() {
	local ns="$1" ingresses chains chain
	ingresses="$(grep -c '^kind: Ingress$' <<<"$2")" || true
	chains="$(grep -E '^ +traefik.ingress.kubernetes.io/router.middlewares:' <<<"$2" | sed 's/.*router.middlewares: *//')" || true
	[[ "$ingresses" -gt 0 && "$(grep -c . <<<"$chains")" == "$ingresses" ]] || fail "$ns: $ingresses Ingresses but middleware chains: $chains"
	while read -r chain; do
		[[ "$chain" == "$ns-collab-editor-hsts@kubernetescrd,"* ]] \
			|| fail "$ns: HSTS is not the first middleware in '$chain', so a 429 from the rate limit has no Strict-Transport-Security"
	done <<<"$chains"
}

out="$(render)"
grep -q 'stsSeconds: 31536000' <<<"$out" || fail "prod renders no stsSeconds: 31536000"
grep -q 'forceSTSHeader: true' <<<"$out" || fail "prod renders no forceSTSHeader: true"
grep -q 'router.middlewares:.*collab-prod-collab-editor-hsts@kubernetescrd' <<<"$out" || fail "the Ingress does not reference the HSTS middleware"
grep -q 'router.middlewares:.*collab-prod-collab-editor-ratelimit@kubernetescrd' <<<"$out" || fail "the Ingress lost the rate limit middleware"
hsts_first collab-prod "$out"
echo "ok 1 - prod sends HSTS through a Traefik middleware, first in every Ingress"

grep -q 'stsIncludeSubdomains: true' <<<"$out" || fail "includeSubDomains is not on"
grep -q 'stsPreload: false' <<<"$out" || fail "preload is not off by default"
echo "ok 2 - includeSubDomains is on, preload is off"

off="$(render --set ingress.hsts.enabled=false)"
! grep -q 'stsSeconds' <<<"$off" || fail "hsts.enabled=false still renders the middleware"
! grep -q -- '-hsts@kubernetescrd' <<<"$off" || fail "hsts.enabled=false still references the middleware"
echo "ok 3 - ingress.hsts.enabled=false removes it"

# render_ns <namespace> [helm args...]: the chart as deploy-eks.sh renders it
# for a namespace, with dev's values outside collab-prod.
render_ns() {
	local ns="$1"
	shift
	local values="$chart/values-dev.yaml"
	[[ "$ns" == collab-prod ]] && values="$chart/values-prod.yaml"
	helm template collab "$chart" --namespace "$ns" -f "$values" \
		--set image.repository=example/collab --set image.tag=test "$@" 2>&1
}

# refused <why> <namespace> [helm args...]: the chart must not render.
refused() {
	local why="$1" ns="$2" out
	shift 2
	if out="$(render_ns "$ns" "$@")"; then
		fail "$why: rendered in $ns: $(grep -E '^ *(- )?host:' <<<"$out" | tr -s ' ' | tr '\n' ' ')"
	fi
	grep -q 'collab-prod' <<<"$out" || fail "$why: refused in $ns, but not by the route check: $out"
}

# refused_host <namespace> <host> [helm args...]: an Ingress for <host> must
# not render. Sets the host both ways (ingress.host before #250,
# ingress.hosts after), so the same case runs against both charts.
refused_host() {
	local ns="$1" host="$2"
	shift 2
	refused "host $host" "$ns" "$@" --set ingress.enabled=true \
		--set-string "ingress.host=$host" --set-string "ingress.hosts[0]=$host"
}

alb=k8s-alb-123.ap-southeast-2.elb.amazonaws.com
for ns in collab-dev collab-loadtest collab-prod-x; do
	for host in "$alb" "K8S-ALB-123.AP-SOUTHEAST-2.ELB.AMAZONAWS.COM." collabeditor.com api.collabeditor.com \
		obs.collabeditor.com "Collabeditor.com." "*.collab.invalid" "*.collabeditor.com"; do
		refused_host "$ns" "$host"
	done
	refused "no host" "$ns" --set ingress.enabled=true --set-string ingress.host= --set 'ingress.hosts=null'
done
# The load-test overlay with its flag turned off is still not production.
refused_host collab-loadtest "$alb" -f "$chart/values-loadtest.yaml" --set loadTest=false
echo "ok 4 - outside collab-prod the chart refuses production's hosts, the ALB name, wildcards and no host"

# template <file>: the documents rendered from templates/<file> (stdin).
template() { awk -v src="# Source: collab-editor/templates/$1" '$0 == src {p=1; next} /^---/ {p=0} p'; }

out="$(render_ns collab-prod | template ingress.yaml)"
hosts="$(grep -E '^    - host:' <<<"$out" | sed 's/.*host: //' | tr -d '"' | tr '\n' ' ')"
[[ "$hosts" == "collabeditor.com api.collabeditor.com " ]] || fail "prod hosts are '$hosts', want collabeditor.com api.collabeditor.com"
grep -A3 -E '^    - http:$' <<<"$out" | grep -q 'path: /healthz' || fail "prod has no host-less /healthz rule for the ALB health check"
grep -A4 -E '^    - http:$' <<<"$out" | grep -q 'pathType: Exact' || fail "the host-less /healthz rule is not Exact"
[[ "$(grep -c -E '^    - http:$' <<<"$out")" == 1 ]] || fail "prod has more than one host-less rule"
refused "healthCheckRoute" collab-dev --set ingress.enabled=true --set 'ingress.hosts={dev.example.test}' --set ingress.healthCheckRoute=true
refused "no host in prod" collab-prod --set 'ingress.hosts=null'
echo "ok 5 - prod serves collabeditor.com and api.collabeditor.com, plus /healthz for any Host (ALB health check)"

out="$(render_ns collab-dev)" || fail "dev does not render: $out"
hosts="$(grep -E '^ *- host:' <<<"$out" | sed 's/.*host: //' | tr -d '"' | tr '\n' ' ')"
[[ "$hosts" == "dev.collabeditor.com " ]] || fail "dev hosts are '$hosts', want dev.collabeditor.com"
grep -q 'router.middlewares:.*collab-dev-collab-editor-hsts@kubernetescrd' <<<"$out" || fail "dev has no HSTS"
! grep -q 'redirectRegex' <<<"$out" || fail "dev renders the obs redirect"
! template ingress.yaml <<<"$out" | grep -q 'path: /healthz' || fail "dev renders the host-less /healthz rule"
hsts_first collab-dev "$out"
echo "ok 6 - dev serves dev.collabeditor.com with HSTS, first in the chain"

out="$(render_ns collab-prod)"
obs="$(template obs-redirect.yaml <<<"$out")"
grep -q 'host: "obs.collabeditor.com"' <<<"$obs" || fail "prod has no Ingress for obs.collabeditor.com"
grep -q 'replacement: "https://ap-southeast-2.console.aws.amazon.com/cloudwatch/home?region=ap-southeast-2#dashboards/dashboard/collab-editor-prod-red"' <<<"$out" \
	|| fail "obs does not redirect to the RED dashboard"
grep -q 'permanent: false' <<<"$out" || fail "the obs redirect is permanent; want 302"
grep -q 'router.middlewares: collab-prod-collab-editor-hsts@kubernetescrd,collab-prod-collab-editor-ratelimit@kubernetescrd,collab-prod-collab-editor-obs-redirect@kubernetescrd' <<<"$obs" \
	|| fail "the obs Ingress does not run HSTS, the rate limit and then the redirect"
none="$(render_ns collab-prod --set-string obs.redirectURL=)"
! grep -qE 'redirectRegex|obs.collabeditor.com' <<<"$none" || fail "an empty obs.redirectURL still renders the redirect"
refused "obs in dev" collab-dev --set-string obs.redirectURL=https://example.test/
for url in http://example.test/ 'https://example.test/$1'; do
	if out="$(render_ns collab-prod --set-string "obs.redirectURL=$url")"; then fail "obs.redirectURL=$url rendered"; fi
done
echo "ok 7 - obs.collabeditor.com redirects to the dashboard in prod only"

# 8. The schema is applied by a pre-install/pre-upgrade hook Job (#295).
out="$(render_ns collab-prod)"
job="$(template migrate-job.yaml <<<"$out")"
[[ -n "$job" ]] || fail "no templates/migrate-job.yaml renders"
grep -q '^kind: Job$' <<<"$job" || fail "the migrate template is not a Job"
grep -q '^apiVersion: batch/v1$' <<<"$job" || fail "the migrate Job is not batch/v1"
grep -q 'helm.sh/hook: pre-install,pre-upgrade' <<<"$job" || fail "the migrate Job is not a pre-install,pre-upgrade hook"
grep -q 'helm.sh/hook-delete-policy: before-hook-creation,hook-succeeded' <<<"$job" || fail "the migrate Job has the wrong hook delete policy"
grep -Eq 'helm.sh/hook-weight: "?-' <<<"$job" || fail "the migrate Job has no negative hook weight"
grep -Eq '^ +args: \["migrate"\]$' <<<"$job" || fail "the migrate Job does not run 'migrate'"
dep_image="$(template deployment.yaml <<<"$out" | grep -E '^ +image:' | head -1 | tr -d ' ')"
[[ -n "$dep_image" && "$(grep -E '^ +image:' <<<"$job" | tr -d ' ')" == "$dep_image" ]] || fail "the migrate Job image differs from the Deployment's ($dep_image)"
# Direct RDS, never PgBouncer: DATABASE_URL of the Job is DATABASE_LISTEN_URL
# of the runtime Secret, which is the direct URL on both routes.
grep -A4 'name: DATABASE_URL$' <<<"$job" | grep -q 'key: DATABASE_LISTEN_URL' || fail "the migrate Job does not take DATABASE_URL from DATABASE_LISTEN_URL (direct RDS)"
! grep -q 'envFrom' <<<"$job" || fail "the migrate Job loads the whole runtime Secret, so DATABASE_URL could be the PgBouncer one"
grep -q 'name: collab-editor-runtime' <<<"$job" || fail "the migrate Job does not use the runtime Secret"
pooled="$(render_ns collab-prod --set pgbouncer.enabled=true | template migrate-job.yaml)"
grep -A4 'name: DATABASE_URL$' <<<"$pooled" | grep -q 'key: DATABASE_LISTEN_URL' || fail "with PgBouncer on, the migrate Job does not use the direct URL"
for want in 'restartPolicy: Never' 'backoffLimit: 1' 'activeDeadlineSeconds: 360' \
	'runAsNonRoot: true' 'allowPrivilegeEscalation: false' 'readOnlyRootFilesystem: true' 'drop: \["ALL"\]' 'requests:' 'limits:'; do
	grep -Eq "$want" <<<"$job" || fail "the migrate Job lacks '$want'"
done
! grep -q ttlSecondsAfterFinished <<<"$job" || fail "the migrate Job has a TTL: a failed Job must stay until the next deploy replaces it (#300)"
off="$(render_ns collab-prod --set migrate.enabled=false)"
[[ -z "$(template migrate-job.yaml <<<"$off")" ]] || fail "migrate.enabled=false still renders the Job"
grep -q 'kind: Deployment' <<<"$off" || fail "migrate.enabled=false removed the Deployment"
echo "ok 8 - the migrate hook Job runs 'migrate' on direct RDS before an install or upgrade, and migrate.enabled=false removes it"

# 9. The login and register limits in collab-prod (#224): the check is on
# the values themselves, so neither the overlay's name nor loadTest matters.
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
# env <rendered> <NAME>: the value of a Deployment env entry.
env_value() { grep -A1 -E "^ +- name: $2$" <<<"$1" | sed -n 's/^ *value: //p' | tr -d '"'; }

out="$(render_ns collab-prod | template deployment.yaml)"
for want in RATE_LIMIT_WINDOW=15m LOGIN_LIMIT_PER_USER_IP=5 LOGIN_LIMIT_PER_IP=30 LOGIN_LIMIT_PER_USER=10 REGISTER_LIMIT_PER_IP=10; do
	got="$(env_value "$out" "${want%%=*}")"
	[[ "$got" == "${want#*=}" ]] || fail "prod renders ${want%%=*}='$got', want ${want#*=}"
done

# limit_refused <why> [helm args...]: collab-prod with values-prod.yaml and
# the args must not render, and must say it is the limit check.
limit_refused() {
	local why="$1" out
	shift
	if out="$(render_ns collab-prod "$@")"; then
		fail "$why: rendered in collab-prod with LOGIN_LIMIT_PER_IP=$(env_value "$out" LOGIN_LIMIT_PER_IP) REGISTER_LIMIT_PER_IP=$(env_value "$out" REGISTER_LIMIT_PER_IP) RATE_LIMIT_WINDOW=$(env_value "$out" RATE_LIMIT_WINDOW)"
	fi
	grep -q 'rateLimits' <<<"$out" || fail "$why: refused, but not by the rate limit check: $out"
}
printf 'rateLimits:\n  loginPerIP: 99999\n' >"$tmp/raised.yaml"
limit_refused "an overlay without loadTest" -f "$tmp/raised.yaml"
cp "$chart/values-loadtest.yaml" "$tmp/limits.yaml"
sed -i.bak '/^loadTest:/d' "$tmp/limits.yaml"
limit_refused "a renamed copy of the load-test overlay without its flag" -f "$tmp/limits.yaml"
limit_refused "the load-test overlay with loadTest=false" -f "$chart/values-loadtest.yaml" --set loadTest=false
for key in loginPerUserIP=6 loginPerIP=31 loginPerUser=11 registerPerIP=11 loginPerIP=1e6 window=14m window=899s window=10m30s window=1m window=1s; do
	limit_refused "--set rateLimits.$key" --set "rateLimits.$key"
done
for bad in loginPerIP=30.5 loginPerIP=0 loginPerIP=-1 loginPerIP=1000001; do
	limit_refused "--set rateLimits.$bad" --set "rateLimits.$bad"
done
limit_refused "--set-string rateLimits.loginPerIP=99999" --set-string rateLimits.loginPerIP=99999
for bad in 900 15min 0.25h "" 15m15m; do
	limit_refused "rateLimits.window=$bad" --set-string "rateLimits.window=$bad"
done
limit_refused "no rateLimits.registerPerIP" --set rateLimits.registerPerIP=null
# Production's values and stricter ones render.
out="$(render_ns collab-prod)" || fail "collab-prod refused production's limits: $out"
for ok in loginPerUserIP=1 loginPerIP=10 loginPerUser=10 registerPerIP=3; do
	out="$(render_ns collab-prod --set "rateLimits.$ok")" || fail "collab-prod refused the lower rateLimits.$ok: $out"
done
for ok in 1h 15m0s 900s 1h30m 24h; do
	out="$(render_ns collab-prod --set-string "rateLimits.window=$ok")" || fail "collab-prod refused the longer rateLimits.window=$ok: $out"
done
# In every namespace a count is a whole number from 1 to 1000000, as the
# server takes it (backend/ratelimit.go), never a string or a float.
for bad in loginPerIP=0 loginPerIP=30.5 registerPerIP=1000001; do
	if out="$(render_ns collab-dev --set "rateLimits.$bad")"; then fail "dev rendered rateLimits.$bad"; fi
	grep -q 'rateLimits' <<<"$out" || fail "dev refused rateLimits.$bad, but not by the rate limit check: $out"
done
if out="$(render_ns collab-dev --set-string rateLimits.loginPerIP=30)"; then fail "dev rendered a string rateLimits.loginPerIP"; fi
# A values file reads numbers as floats; 1000000 must still render as digits.
printf 'rateLimits:\n  loginPerIP: 1000000\n' >"$tmp/million.yaml"
out="$(render_ns collab-dev -f "$tmp/million.yaml" | template deployment.yaml)" || fail "dev refused rateLimits.loginPerIP: 1000000: $out"
[[ "$(env_value "$out" LOGIN_LIMIT_PER_IP)" == 1000000 ]] || fail "rateLimits.loginPerIP: 1000000 renders as '$(env_value "$out" LOGIN_LIMIT_PER_IP)', which the server cannot read"
# The load-test overlay keeps working outside collab-prod.
out="$(render_ns collab-dev -f "$chart/values-loadtest.yaml" | template deployment.yaml)" || fail "dev + values-loadtest.yaml does not render: $out"
[[ "$(env_value "$out" LOGIN_LIMIT_PER_IP)" == 100000 ]] || fail "dev + values-loadtest.yaml renders LOGIN_LIMIT_PER_IP=$(env_value "$out" LOGIN_LIMIT_PER_IP), want 100000"
[[ "$(env_value "$out" REGISTER_LIMIT_PER_IP)" == 100000 ]] || fail "dev + values-loadtest.yaml renders REGISTER_LIMIT_PER_IP=$(env_value "$out" REGISTER_LIMIT_PER_IP), want 100000"
if out="$(render_ns collab-prod -f "$chart/values-loadtest.yaml")"; then fail "prod + values-loadtest.yaml rendered"; fi
echo "ok 9 - collab-prod refuses login and register limits above production's however they are set; dev takes the load-test overlay"

# 10. helm lint, as each deploy layers the values files.
lint() { helm lint "$chart" --strict --set image.repository=example/collab --set image.tag=test "$@" >"$tmp/lint.log" 2>&1 || fail "helm lint $*: $(cat "$tmp/lint.log")"; }
lint --namespace collab-dev -f "$chart/values-dev.yaml"
lint --namespace collab-prod -f "$chart/values-prod.yaml"
lint --namespace collab-dev -f "$chart/values-dev.yaml" -f "$chart/values-loadtest.yaml"
echo "ok 10 - helm lint passes for dev, prod and dev + the load-test overlay"

# 11. The session cookie is Secure on every HTTPS release (#294). Dev runs with
# appEnv: development but is public on https://dev.collabeditor.com.
# cookie_secure: the COOKIE_SECURE value the Deployment renders (stdin).
cookie_secure() { template deployment.yaml | grep -A1 -E '^ +- name: COOKIE_SECURE$' | sed -n 's/^ *value: //p' | tr -d '"'; }
for ns in collab-dev collab-prod; do
	out="$(render_ns "$ns")" || fail "$ns does not render: $out"
	[[ "$(cookie_secure <<<"$out")" == true ]] || fail "$ns renders COOKIE_SECURE='$(cookie_secure <<<"$out")', want true"
done
out="$(render_ns collab-dev -f "$chart/values-loadtest.yaml")" || fail "dev with the load-test overlay does not render: $out"
[[ "$(cookie_secure <<<"$out")" == true ]] || fail "the load-test overlay renders COOKIE_SECURE='$(cookie_secure <<<"$out")', want true"
# #236 F2: dev's appEnv (development) in collab-prod; the cookie must not
# follow it. values-dev.yaml itself no longer renders there: its
# dev.collabeditor.com host is refused by the route check (#250), so the case
# is prod's values with dev's appEnv.
if out="$(helm template collab "$chart" --namespace collab-prod -f "$chart/values-dev.yaml" \
	--set image.repository=example/collab --set image.tag=test 2>&1)"; then
	fail "values-dev.yaml rendered in collab-prod"
fi
grep -q 'must not be deployed to collab-prod' <<<"$out" || fail "values-dev.yaml in collab-prod refused, but not by the route check: $out"
out="$(render_ns collab-prod --set appEnv=development)" || fail "collab-prod with appEnv=development does not render: $out"
[[ "$(cookie_secure <<<"$out")" == true ]] || fail "collab-prod with appEnv=development renders COOKIE_SECURE='$(cookie_secure <<<"$out")', want true"
# not_secure_refused <why> <namespace> [helm args...]
not_secure_refused() {
	local why="$1" ns="$2" out
	shift 2
	if out="$(render_ns "$ns" --set cookieSecure=false "$@")"; then fail "$why: cookieSecure=false rendered in $ns"; fi
	grep -q 'cookieSecure' <<<"$out" || fail "$why: refused in $ns, but not by the cookie check: $out"
}
not_secure_refused "dev behind the ALB" collab-dev
not_secure_refused "prod behind the ALB" collab-prod
not_secure_refused "prod without an Ingress" collab-prod --set ingress.enabled=false
out="$(render_ns collab-dev --set cookieSecure=false --set ingress.enabled=false)" || fail "cookieSecure=false without an Ingress outside collab-prod does not render: $out"
[[ "$(cookie_secure <<<"$out")" == false ]] || fail "cookieSecure=false renders COOKIE_SECURE='$(cookie_secure <<<"$out")', want false"
echo "ok 11 - every HTTPS release, dev included, sets COOKIE_SECURE=true whatever appEnv says"

# 12. Requests and limits of every container (#319). resource_of <section>
# <key>: the value in the container's resources block (stdin: one template).
resource_of() {
	awk -v section="$1:" -v key="$2:" '
		$1 == "resources:" { inside = 1; part = ""; next }
		inside && ($1 == "requests:" || $1 == "limits:") { part = $1; next }
		inside && $1 != "cpu:" && $1 != "memory:" { inside = 0 }
		inside && part == section && $1 == key { print $2 }'
}
for ns in collab-dev collab-prod; do
	out="$(render_ns "$ns")" || fail "$ns does not render: $out"
	[[ "$(grep -cE '^ +image:' <<<"$out")" == 2 ]] || fail "$ns renders other containers than the app and the migrate Job: add them to this check"
	for tpl in deployment.yaml migrate-job.yaml; do
		for section in requests limits; do
			for key in cpu memory; do
				[[ -n "$(template "$tpl" <<<"$out" | resource_of "$section" "$key")" ]] || fail "$ns: the container in $tpl has no $key in resources.$section"
			done
		done
	done
done
echo "ok 12 - every container has CPU and memory requests and limits, in prod and dev"

# 13. Edge compression (#341). The app Ingress (not the obs redirect, whose
# 302 carries only its status text) runs HSTS, the rate limit and then compress, so a request
# the limiter rejects is never compressed.
for ns in collab-dev collab-prod; do
	out="$(render_ns "$ns")" || fail "$ns does not render: $out"
	ing="$(template ingress.yaml <<<"$out")"
	mw="$(awk '/^---/ {if (p) exit; buf=""; next} {buf = buf $0 "\n"} /^  name: collab-editor-compress$/ {p=1} END {if (p) printf "%s", buf}' <<<"$ing")"
	[[ -n "$mw" ]] || fail "$ns renders no collab-editor-compress Middleware"
	grep -q '^kind: Middleware$' <<<"$mw" || fail "$ns: collab-editor-compress is not a Middleware"
	grep -q '^apiVersion: traefik.io/v1alpha1$' <<<"$mw" || fail "$ns: collab-editor-compress is not traefik.io/v1alpha1"
	encodings="$(awk '/^    encodings:$/ {p=1; next} p && /^      - / {sub(/^      - /, ""); printf "%s ", $0; next} {p=0}' <<<"$mw")"
	[[ "$encodings" == "br gzip " ]] || fail "$ns: compress encodings are '$encodings', want br gzip (Brotli first)"
	grep -q '^    minResponseBodyBytes: 1024$' <<<"$mw" || fail "$ns: compress has no minResponseBodyBytes: 1024"
	chain="$(grep -E '^ +traefik.ingress.kubernetes.io/router.middlewares:' <<<"$ing" | sed 's/.*router.middlewares: *//')"
	[[ "$chain" == "$ns-collab-editor-hsts@kubernetescrd,$ns-collab-editor-ratelimit@kubernetescrd,$ns-collab-editor-compress@kubernetescrd" ]] \
		|| fail "$ns: app Ingress chain is '$chain', want HSTS, the rate limit, then compress"
	hsts_first "$ns" "$out"
done
obs="$(render_ns collab-prod | template obs-redirect.yaml)"
! grep -q -- '-compress@kubernetescrd' <<<"$obs" || fail "the obs Ingress runs compress; its 302 carries only its status text"
off="$(render_ns collab-prod --set ingress.compress.enabled=false)" || fail "compress.enabled=false does not render: $off"
! grep -q 'collab-editor-compress' <<<"$off" || fail "ingress.compress.enabled=false still renders or references the compress Middleware"
grep -q 'router.middlewares: collab-prod-collab-editor-hsts@kubernetescrd,collab-prod-collab-editor-ratelimit@kubernetescrd$' <<<"$off" \
	|| fail "ingress.compress.enabled=false changed the rest of the chain"
for bad in 'ingress.compress.encodings=null' 'ingress.compress.encodings={}' 'ingress.compress.encodings={deflate}' 'ingress.compress.encodings={br,br}' \
	'ingress.compress.minResponseBodyBytes=null' 'ingress.compress.minResponseBodyBytes=-1' 'ingress.compress.minResponseBodyBytes=0' 'ingress.compress.minResponseBodyBytes=10.5'; do
	if out="$(render_ns collab-prod --set "$bad")"; then fail "--set $bad rendered"; fi
	grep -q 'ingress.compress' <<<"$out" || fail "--set $bad refused, but not by the compress check: $out"
done
if out="$(render_ns collab-prod --set-string ingress.compress.minResponseBodyBytes=1024)"; then fail "a string minResponseBodyBytes rendered"; fi
out="$(render_ns collab-prod --set 'ingress.compress.encodings={zstd,br,gzip}')" || fail "zstd,br,gzip refused: $out"
echo "ok 13 - the app Ingress compresses with Brotli and gzip after HSTS and the rate limit, in prod and dev; enabled=false removes it"
# 14. Tracing (#117): on in prod (#381), off in dev and with the flag off; on,
# the endpoint and the token come only from the Secret.
out="$(render_ns collab-dev)" || fail "collab-dev does not render: $out"
! grep -qE 'OTEL_|OTLP_|TRACE_SAMPLE_RATIO' <<<"$out" || fail "collab-dev renders tracing variables while tracing.enabled is false"
out="$(render --set tracing.enabled=false)" || fail "tracing.enabled=false does not render: $out"
! grep -qE 'OTEL_|OTLP_|TRACE_SAMPLE_RATIO' <<<"$out" || fail "prod renders tracing variables while tracing.enabled is false"
out="$(render_ns collab-prod)" || fail "collab-prod does not render: $out"
grep -q -- '- name: OTEL_EXPORTER_OTLP_ENDPOINT$' <<<"$out" || fail "collab-prod does not render tracing (#381)"
grep -A1 -- '- name: TRACE_SAMPLE_RATIO$' <<<"$out" | grep -q 'value: "1"' || fail "collab-prod does not keep every trace (#381)"
out="$(render --set tracing.enabled=true --set tracing.sampleRatio=0.2)" || fail "tracing.enabled=true does not render: $out"
dep="$(template deployment.yaml <<<"$out")"
for var in OTEL_EXPORTER_OTLP_ENDPOINT OTLP_AUTHORIZATION; do
	grep -A4 -- "- name: $var\$" <<<"$dep" | grep -q 'secretKeyRef:' || fail "$var is not read from the Secret"
	grep -A4 -- "- name: $var\$" <<<"$dep" | grep -q 'name: otel-traces' || fail "$var is not read from the Secret otel-traces"
done
grep -A1 -- '- name: OTEL_EXPORTER_OTLP_HEADERS$' <<<"$dep" | grep -q 'value: "Authorization=$(OTLP_AUTHORIZATION)"' \
	|| fail "OTEL_EXPORTER_OTLP_HEADERS is not composed from the Secret's authorization key"
grep -A1 -- '- name: TRACE_SAMPLE_RATIO$' <<<"$dep" | grep -q 'value: "0.2"' || fail "tracing.sampleRatio is not passed as TRACE_SAMPLE_RATIO"
! grep -qiE 'grafana\.net|Basic ' <<<"$out" || fail "an endpoint or token is rendered as a literal"
out="$(render --set tracing.enabled=true --set tracing.secretName= 2>&1)" && fail "tracing.enabled without secretName rendered"
grep -q 'tracing.enabled needs tracing.secretName' <<<"$out" || fail "missing secretName: unexpected error: $out"
echo "ok 14 - tracing is on in prod and off in dev; on, the endpoint and the token come only from the Secret"

# 15. Cross-pod sync fan-out (#184) stays off with one replica, in prod and
# dev, until #189 turns it on together with the replicas; the LISTEN
# connection reads DATABASE_LISTEN_URL from the runtime Secret (envFrom).
for ns in collab-dev collab-prod; do
	out="$(render_ns "$ns")" || fail "$ns does not render: $out"
	[[ "$(grep -A1 'name: SYNC_FANOUT$' <<<"$out" | awk '$1 == "value:" { print $2 }')" == '"off"' ]] || fail "$ns: SYNC_FANOUT is not \"off\""
	[[ "$(awk '$1 == "replicas:" { print $2 }' <<<"$out")" == 1 ]] || fail "$ns: more than one replica"
done
out="$(render --set sync.fanout=postgres)" || fail "sync.fanout=postgres does not render: $out"
[[ "$(grep -A1 'name: SYNC_FANOUT$' <<<"$out" | awk '$1 == "value:" { print $2 }')" == '"postgres"' ]] || fail "sync.fanout=postgres does not set SYNC_FANOUT"
echo "ok 15 - sync fan-out is off by default with one replica, and sync.fanout=postgres turns it on"

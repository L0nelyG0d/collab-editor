#!/usr/bin/env bash
# Tests for the app Helm chart (`make test-chart`, CI job "chart"). Needs helm.
#
#   1. prod sends Strict-Transport-Security from the edge (#277): a Traefik
#      headers Middleware with a one-year max-age and forceSTSHeader (TLS ends
#      at the ALB, so Traefik sees plain HTTP), referenced by the Ingress
#   2. includeSubDomains is on (every subdomain is HTTPS only, #289); preload
#      stays off
#   3. ingress.hsts.enabled=false removes the Middleware and its reference
#   4. a release outside collab-prod cannot take production's traffic (#250):
#      no Ingress without a host, no production host (collabeditor.com, api.,
#      obs.), no ALB DNS name (*.elb.amazonaws.com) and no wildcard host
#   5. prod serves collabeditor.com and api.collabeditor.com, and /healthz for
#      any Host (the ALB health check sends the node IP)
#   6. dev serves dev.collabeditor.com only, with HSTS (#289)
#   7. obs.collabeditor.com redirects (302) to obs.redirectURL in prod only,
#      and nothing renders while the URL is empty
#   8. a pre-install/pre-upgrade hook Job runs `migrate` on the direct RDS URL
#      with the Deployment's image and security context (#295);
#      migrate.enabled=false removes it
#   9. every release served through the ALB (HTTPS) sets COOKIE_SECURE=true,
#      dev included and whatever appEnv says (#294); the chart refuses
#      cookieSecure: false for a release with an Ingress or in collab-prod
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

out="$(render)"
grep -q 'stsSeconds: 31536000' <<<"$out" || fail "prod renders no stsSeconds: 31536000"
grep -q 'forceSTSHeader: true' <<<"$out" || fail "prod renders no forceSTSHeader: true"
grep -q 'router.middlewares:.*collab-prod-collab-editor-hsts@kubernetescrd' <<<"$out" || fail "the Ingress does not reference the HSTS middleware"
grep -q 'router.middlewares:.*collab-prod-collab-editor-ratelimit@kubernetescrd' <<<"$out" || fail "the Ingress lost the rate limit middleware"
echo "ok 1 - prod sends HSTS through a Traefik middleware"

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
echo "ok 6 - dev serves dev.collabeditor.com with HSTS"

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

# 9. The session cookie is Secure on every HTTPS release (#294). Dev runs with
# appEnv: development but is public on https://dev.collabeditor.com.
# cookie_secure: the COOKIE_SECURE value the Deployment renders (stdin).
cookie_secure() { template deployment.yaml | grep -A1 -E '^ +- name: COOKIE_SECURE$' | sed -n 's/^ *value: //p' | tr -d '"'; }
for ns in collab-dev collab-prod; do
	out="$(render_ns "$ns")" || fail "$ns does not render: $out"
	[[ "$(cookie_secure <<<"$out")" == true ]] || fail "$ns renders COOKIE_SECURE='$(cookie_secure <<<"$out")', want true"
done
out="$(render_ns collab-dev -f "$chart/values-loadtest.yaml")" || fail "dev with the load-test overlay does not render: $out"
[[ "$(cookie_secure <<<"$out")" == true ]] || fail "the load-test overlay renders COOKIE_SECURE='$(cookie_secure <<<"$out")', want true"
# #236 F2: dev's values in collab-prod render APP_ENV=development; the cookie
# must not follow it.
out="$(helm template collab "$chart" --namespace collab-prod -f "$chart/values-dev.yaml" \
	--set image.repository=example/collab --set image.tag=test 2>&1)" || fail "values-dev.yaml in collab-prod does not render: $out"
[[ "$(cookie_secure <<<"$out")" == true ]] || fail "values-dev.yaml in collab-prod renders COOKIE_SECURE='$(cookie_secure <<<"$out")', want true"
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
echo "ok 9 - every HTTPS release, dev included, sets COOKIE_SECURE=true whatever appEnv says"

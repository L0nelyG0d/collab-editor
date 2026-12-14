#!/usr/bin/env bash
# Tests for the app Helm chart (`make test-chart`, CI job "chart"). Needs helm.
#
#   1. prod sends Strict-Transport-Security from the edge (#277): a Traefik
#      headers Middleware with a one-year max-age and forceSTSHeader (TLS ends
#      at the ALB, so Traefik sees plain HTTP), referenced by the Ingress
#   2. includeSubDomains and preload stay off until the subdomains serve HTTPS
#   3. ingress.hsts.enabled=false removes the Middleware and its reference
#   4. a release outside collab-prod cannot take production's traffic (#250):
#      no Ingress without a host, no production host (collabeditor.com, api.,
#      obs.), no ALB DNS name (*.elb.amazonaws.com) and no wildcard host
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

grep -q 'stsIncludeSubdomains: false' <<<"$out" || fail "includeSubDomains is not off by default"
grep -q 'stsPreload: false' <<<"$out" || fail "preload is not off by default"
echo "ok 2 - includeSubDomains and preload are off"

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

out="$(render_ns collab-prod)"
hosts="$(grep -E '^    - host:' <<<"$out" | sed 's/.*host: //' | tr -d '"' | tr '\n' ' ')"
[[ "$hosts" == "collabeditor.com api.collabeditor.com " ]] || fail "prod hosts are '$hosts', want collabeditor.com api.collabeditor.com"
grep -A3 -E '^    - http:$' <<<"$out" | grep -q 'path: /healthz' || fail "prod has no host-less /healthz rule for the ALB health check"
grep -A4 -E '^    - http:$' <<<"$out" | grep -q 'pathType: Exact' || fail "the host-less /healthz rule is not Exact"
[[ "$(grep -c -E '^    - http:$' <<<"$out")" == 1 ]] || fail "prod has more than one host-less rule"
refused "healthCheckRoute" collab-dev --set ingress.enabled=true --set 'ingress.hosts={dev.example.test}' --set ingress.healthCheckRoute=true
refused "no host in prod" collab-prod --set 'ingress.hosts=null'
echo "ok 5 - prod serves collabeditor.com and api.collabeditor.com, plus /healthz for any Host (ALB health check)"

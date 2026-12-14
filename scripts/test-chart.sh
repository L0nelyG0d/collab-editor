#!/usr/bin/env bash
# Tests for the app Helm chart (`make test-chart`, CI job "chart"). Needs helm.
#
#   1. prod sends Strict-Transport-Security from the edge (#277): a Traefik
#      headers Middleware with a one-year max-age and forceSTSHeader (TLS ends
#      at the ALB, so Traefik sees plain HTTP), referenced by the Ingress
#   2. includeSubDomains and preload stay off until the subdomains serve HTTPS
#   3. ingress.hsts.enabled=false removes the Middleware and its reference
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

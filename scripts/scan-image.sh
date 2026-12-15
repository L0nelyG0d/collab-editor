#!/usr/bin/env bash
# Vulnerability gate for the app image (#11 criterion 6, #323).
# Usage: scan-image.sh <image>   (an image in the local Docker)
#
#   CRITICAL  blocks, with or without a fix (_docs/rules.md section 4)
#   HIGH      blocks only when a fix exists
#
# Both scans always run, so one run shows every reason. A scanner that cannot
# run (no database, no image) fails the gate too.
set -euo pipefail

image="${1:?usage: scan-image.sh <image>}"

trivy() {
	docker run --rm -v /var/run/docker.sock:/var/run/docker.sock -v trivy-cache:/root/.cache/trivy \
		aquasec/trivy:0.77.0@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36 \
		image --no-progress --exit-code 1 "$@" "$image"
}

failed=0
echo "scan-image: CRITICAL, fixed or not"
trivy --severity CRITICAL || failed=1
echo "scan-image: HIGH with a fix"
trivy --severity HIGH --ignore-unfixed || failed=1
if [ "$failed" != 0 ]; then
	echo "::error::The image has a blocking finding (any CRITICAL, or a HIGH with a fix), or it could not be scanned. It is not deployed." >&2
	exit 1
fi
echo "scan-image: no blocking finding"

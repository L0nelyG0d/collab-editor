#!/usr/bin/env bash
# Runs one tier of the load test against one base URL:
#
#   docs/load-testing/run.sh <tier> [base-url]
#
# tier: smoke, 1k, 5k, 10k, 25k, 50k, 75k or 100k. base-url defaults to
# http://localhost:8080. Every other parameter is an environment variable
# (README.md, "Parameters"), for example:
#
#   RAMP_UP=5m HOLD=10m PERSONAS=reader=70,editor=30 docs/load-testing/run.sh 1k
#
# Above the 1k tier the run needs CONFIRM_COST=yes; a base URL that is not
# local needs ALLOW_PROD=yes. k6 itself enforces both (k6/config.js), so a
# direct `k6 run` is held to them too.
#
# SHARD=i/n runs shard i of n: 1/n of every scenario (k6 execution segments),
# for n generators that together run the whole tier.
#
# Uses a local k6 when one is on PATH (K6_RUNNER=local), else the official
# Docker image (K6_RUNNER=docker, image K6_IMAGE, host network so that
# localhost is the host's). The summary JSON goes to RESULTS_DIR.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

usage() {
	sed -n '2,22p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
}

[ $# -ge 1 ] && [ $# -le 2 ] || usage
case "$1" in -h | --help) usage ;; esac

export TIER="$1"
export BASE_URL="${2:-${BASE_URL:-http://localhost:8080}}"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
RESULTS_DIR="${RESULTS_DIR:-$HERE/results/$TIER-$stamp}"
mkdir -p "$RESULTS_DIR"

# Every variable the suite reads (README.md, "Parameters").
VARS=(TIER BASE_URL USERS SESSION PEAK_WINDOW RAMP_UP HOLD ARRIVAL_RATE BROWSER_VUS PERSONAS
	SCENARIOS SEED_DOCS SEED_DOCS_PER_OWNER SEED_PARAGRAPHS TYPING_CPM COALESCE_MS THINK_SCALE RUN_ID CLIENT_IP_SPOOF LOADTEST_PASSWORD
	ERROR_RATE_MAX P95_MS P99_MS AUTH_P95_MS WS_JOIN_P95_MS WS_ACK_P95_MS LCP_P95_MS FCP_P95_MS
	INP_P95_MS UI_ERROR_RATE_MAX COLLAB_P95_MS CHECKS_MIN CONFIRM_COST ALLOW_PROD LOCAL_HOSTS MOCK_EXTERNAL K6_BROWSER_HEADLESS)

refuse() {
	echo "run.sh: $*" >&2
	# The exit code of a run refused before it starts, as k6 and plan.mjs use.
	exit 107
}

# k6 reads the execution segment only from its flags; in the environment
# K6_EXECUTION_SEGMENT is ignored and the shard would run the whole tier.
if [ -n "${K6_EXECUTION_SEGMENT:-}${K6_EXECUTION_SEGMENT_SEQUENCE:-}" ]; then
	refuse "k6 ignores K6_EXECUTION_SEGMENT and K6_EXECUTION_SEGMENT_SEQUENCE in the environment; use SHARD=i/n"
fi
segment=()
if [ -n "${SHARD:-}" ]; then
	[[ "$SHARD" =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] || refuse "SHARD must be i/n, for example 2/4, got \"$SHARD\""
	i="${BASH_REMATCH[1]}" n="${BASH_REMATCH[2]}"
	[ "$i" -le "$n" ] && [ "$n" -le 64 ] || refuse "SHARD must be i/n with 1 <= i <= n <= 64, got $SHARD"
	if [ "$n" -gt 1 ]; then
		# Shard i of n runs (i-1)/n:i/n of the sequence 0,1/n,...,1, so the n
		# shards split every scenario's VUs and arrivals between them exactly.
		from=0 to=1
		[ "$i" -gt 1 ] && from="$((i - 1))/$n"
		[ "$i" -lt "$n" ] && to="$i/$n"
		seq=0
		for ((k = 1; k < n; k++)); do seq="$seq,$k/$n"; done
		segment=(--execution-segment "$from:$to" --execution-segment-sequence "$seq,1")
	fi
fi

# The plan (Little's Law) before anything starts, when Node is available.
if command -v node >/dev/null 2>&1; then
	node "$HERE/plan.mjs" --run || exit $?
fi

runner="${K6_RUNNER:-}"
if [ -z "$runner" ]; then
	if command -v k6 >/dev/null 2>&1; then runner=local; else runner=docker; fi
fi

# No anonymous usage report to Grafana from a load test. K6_ADDRESS opens
# k6's REST API (live VUs and counters) for tools/sample.mjs.
args=(run --no-usage-report --summary-trend-stats 'avg,min,med,p(95),p(99),max')
if [ -n "${K6_ADDRESS:-}" ]; then args+=(--address "$K6_ADDRESS"); fi
if [ -n "${K6_OUT:-}" ]; then args+=(--out "$K6_OUT"); fi
args+=("${segment[@]}")
# Extra k6 flags, for example --verbose.
if [ -n "${K6_ARGS:-}" ]; then
	read -r -a extra <<<"$K6_ARGS"
	args+=("${extra[@]}")
fi

echo "run.sh: tier $TIER${SHARD:+, shard $SHARD} against $BASE_URL with $runner k6; results in $RESULTS_DIR"
status=0
case "$runner" in
local)
	export SUMMARY_FILE="$RESULTS_DIR/summary.json"
	(cd "$HERE" && k6 "${args[@]}" k6/main.js) || status=$?
	;;
docker)
	# The browser image also runs the protocol scenarios. Pinned by digest:
	# grafana/k6:2.4.0-with-browser.
	image="${K6_IMAGE:-grafana/k6:2.4.0-with-browser@sha256:3bf4f075f693201c0b884058fc3fb8a8b37ab574f4f3d54d1073feea69596a4e}"
	envs=(-e "SUMMARY_FILE=/results/summary.json")
	# By name only: docker copies the value from this environment, so no
	# value (LOADTEST_PASSWORD) shows in the host's process list.
	for v in "${VARS[@]}"; do
		if [ -n "${!v:-}" ]; then
			export "${v?}"
			envs+=(-e "$v")
		fi
	done
	# k6's own settings (K6_PROMETHEUS_RW_SERVER_URL and the like), and
	# K6_ARGS, so that k6/config.js sees a flag that would turn the
	# thresholds of a production run off (#210).
	while IFS= read -r v; do
		case "$v" in K6_RUNNER | K6_IMAGE | K6_OUT | K6_ADDRESS | K6_BROWSER_HEADLESS) ;; *) envs+=(-e "$v") ;; esac
	done < <(compgen -e | grep '^K6_' || true)
	docker run --rm --network host --user "$(id -u):$(id -g)" \
		-v "$HERE:/suite:ro" -v "$RESULTS_DIR:/results" -w /suite \
		"${envs[@]}" "$image" "${args[@]}" k6/main.js || status=$?
	;;
*)
	echo "run.sh: K6_RUNNER must be local or docker" >&2
	exit 2
	;;
esac

# A production run leaves its accounts until they are deleted (#197).
if [ "${ALLOW_PROD:-}" = yes ]; then
	echo "run.sh: delete this run's accounts and documents when every generator is done:" >&2
	echo "  psql \"\$DATABASE_URL\" -v run_id=${RUN_ID:-<RUN_ID>} -v commit=yes -f docs/load-testing/cleanup.sql" >&2
fi
exit "$status"


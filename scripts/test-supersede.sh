#!/usr/bin/env bash
# Tests for scripts/supersede.sh and the deploy workflow's supersede wiring
# (#291, `make test-supersede`, CI job "chart" runs it too).
#
# The supersede job holds an `actions: write` token and cancels Deploy runs.
# These tests run the script offline against a stub `gh` that serves fixture
# JSON and records every call; nothing reaches GitHub. They pin that only an
# older run of the Deploy workflow on main, waiting for the production
# approval, whose commit is not the head of main, is cancelled; never this
# run, a newer run, a run that is rolling out, or a run of another workflow,
# branch, repository or environment; and that an API error cancels nothing
# and does not skip the prod deploy.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
script="$ROOT/scripts/supersede.sh"
wf="$ROOT/.github/workflows/deploy.yml"

REPO=owner/repo
HEAD_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
OLD=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
OLD2=cccccccccccccccccccccccccccccccccccccccc
OWN_ID=900
OWN_NUM=50

failures=0
fail() {
	echo "FAIL: $*" >&2
	failures=$((failures + 1))
}
ok() { echo "ok - $*"; }

d="$(mktemp -d)"
trap 'rm -rf "$d"' EXIT
mkdir -p "$d/bin"

# Stub gh: answers only the calls supersede.sh is meant to make, from fixture
# files in $STUB_DIR, and records them. A file fail-<key> holding N makes the
# next N calls for <key> fail like gh does on an HTTP error (JSON body on
# stdout, message on stderr, exit 1). Anything else is recorded as unexpected.
cat >"$d/bin/gh" <<EOF
#!/usr/bin/env bash
set -u
d="\$STUB_DIR"
repo="$REPO"
EOF
cat >>"$d/bin/gh" <<'EOF'
printf '%s\n' "$*" >>"$d/calls.log"
unexpected() {
	printf '%s\n' "$*" >>"$d/unexpected.log"
	echo "stub gh: unexpected call: $*" >&2
	exit 99
}
[ "${1:-}" = api ] || unexpected "$@"
shift
method=GET
if [ "${1:-}" = -X ]; then
	method="${2:-}"
	shift 2
fi
path="${1:-}"
[ $# -eq 1 ] || unexpected "api $*"
fail_now() {
	local f="$d/fail-$1" n
	[ -f "$f" ] || return 1
	n="$(cat "$f")"
	[ "$n" -gt 0 ] || return 1
	echo $((n - 1)) >"$f"
	return 0
}
http_error() {
	echo '{"message":"Server Error","status":"502"}'
	echo "gh: Server Error (HTTP 502)" >&2
	exit 1
}
runs_path="repos/$repo/actions/runs/"
case "$method $path" in
"GET repos/$repo/git/ref/heads/main")
	fail_now head && http_error
	cat "$d/head.json"
	;;
"GET repos/$repo/actions/workflows/deploy.yml/runs?status=waiting&per_page=100")
	fail_now runs && http_error
	cat "$d/runs.json"
	;;
"GET $runs_path"*/pending_deployments)
	id="${path#"$runs_path"}"
	id="${id%/pending_deployments}"
	fail_now "pending-$id" && http_error
	if [ -f "$d/pending-$id.json" ]; then cat "$d/pending-$id.json"; else cat "$d/pending.json"; fi
	;;
"POST $runs_path"*/cancel)
	id="${path#"$runs_path"}"
	id="${id%/cancel}"
	fail_now "cancel-$id" && http_error
	echo "$id" >>"$d/cancelled.log"
	echo '{}'
	;;
"GET $runs_path"*)
	id="${path#"$runs_path"}"
	case "$id" in *[!0-9]* | '') unexpected "api $path" ;; esac
	fail_now "run-$id" && http_error
	if [ -f "$d/run-$id.json" ]; then
		cat "$d/run-$id.json"
	else
		jq --argjson id "$id" '.workflow_runs[] | select(.id == $id)' "$d/runs.json"
	fi
	;;
*) unexpected "api -X $method $path" ;;
esac
EOF
chmod +x "$d/bin/gh"

# One workflow run as the list endpoint returns it.
# run_json <id> <run_number> <status> <sha> [branch] [path] [repository]
run_json() {
	jq -n --argjson id "$1" --argjson n "$2" --arg st "$3" --arg sha "$4" \
		--arg br "${5:-main}" --arg path "${6:-.github/workflows/deploy.yml}" --arg repo "${7:-$REPO}" \
		'{id: $id, run_number: $n, run_attempt: 1, status: $st, conclusion: null,
		  event: "workflow_run", head_branch: $br, head_sha: $sha, path: $path,
		  workflow_id: 447360411, repository: {full_name: $repo}, head_repository: {full_name: $repo}}'
}
# Reads run objects on stdin and writes them as the list answer.
set_runs() { jq -s '{total_count: length, workflow_runs: .}' >"$d/runs.json"; }
pending_env() { # pending_env <file> <environment>...
	local f="$1"
	shift
	printf '%s\n' "$@" | jq -R '{environment: {id: 1, name: .}, wait_timer: 0, current_user_can_approve: true, reviewers: []}' |
		jq -s . >"$f"
}

reset() {
	find "$d" -mindepth 1 -maxdepth 1 ! -name bin -exec rm -rf {} +
	jq -n --arg sha "$HEAD_SHA" '{ref: "refs/heads/main", object: {sha: $sha, type: "commit"}}' >"$d/head.json"
	pending_env "$d/pending.json" production
	set_runs </dev/null
}

# run_supersede [VAR=value ...]: runs the script with the stub first on PATH and
# no token in the environment; sets $status and $out.
run_supersede() {
	set +e
	out="$(cd "$d" && env -u GH_TOKEN -u GITHUB_TOKEN PATH="$d/bin:$PATH" STUB_DIR="$d" \
		GITHUB_REPOSITORY="$REPO" GITHUB_RUN_ID="$OWN_ID" GITHUB_RUN_NUMBER="$OWN_NUM" \
		SUPERSEDE_RETRY_DELAY=0 "$@" "$script" 2>&1)"
	status=$?
	set -e
}
cancelled() { if [ -f "$d/cancelled.log" ]; then sort -n "$d/cancelled.log" | paste -sd' ' -; fi; }
# expect <case> <want exit status> <want cancelled ids, space separated>
expect() {
	local name="$1" want_status="$2" want="$3" got
	got="$(cancelled)"
	if [ -f "$d/unexpected.log" ]; then
		fail "$name: unexpected gh calls: $(paste -sd';' "$d/unexpected.log")"
	elif [ "$status" != "$want_status" ]; then
		fail "$name: exit status $status, want $want_status. Output: $out"
	elif [ "$got" != "$want" ]; then
		fail "$name: cancelled [$got], want [$want]. Output: $out"
	else
		ok "$name"
	fi
}

# --- The workflow ----------------------------------------------------------

# Prints one job of deploy.yml, from its key to the next job.
job_block() { awk -v j="  $1:" '$0 == j {on = 1; print; next} on && /^  [A-Za-z0-9_-]+:/ {exit} on {print}' "$wf"; }

supersede_job="$(job_block supersede)"
if ! grep -qx '        run: scripts/supersede.sh' <<<"$supersede_job"; then
	fail "workflow: the supersede job does not run scripts/supersede.sh"
elif grep -q -e 'select(' -e '--jq' <<<"$supersede_job" || grep -q '/cancel' "$wf"; then
	fail "workflow: runs are still selected or cancelled inline in deploy.yml"
else
	ok "workflow: the supersede job runs the tested script"
fi

perms="$(awk '/^    permissions:/ {on = 1; next} on && /^      / {print; next} on {exit}' <<<"$supersede_job" | sed 's/^ *//' | sort | paste -sd',' -)"
if [ "$perms" != "actions: write,contents: read" ]; then
	fail "workflow: the supersede job's permissions are [$perms], want exactly actions: write and contents: read"
elif [ "$(grep -c 'actions: write' "$wf")" != 1 ]; then
	fail "workflow: actions: write appears outside the supersede job"
else
	ok "workflow: only the supersede job holds actions: write"
fi

prod_job="$(job_block deploy-prod)"
prod_if="$(grep -m1 '^    if:' <<<"$prod_job" || true)"
if [ -z "$prod_if" ]; then
	fail "workflow: deploy-prod has no if:, so a failed supersede job skips the prod deploy"
elif ! grep -qF '!cancelled()' <<<"$prod_if" || grep -qF 'always()' <<<"$prod_if"; then
	fail "workflow: deploy-prod's if: must use !cancelled() (not always()): $prod_if"
elif ! grep -qF "needs.build.result == 'success'" <<<"$prod_if" ||
	! grep -qF "needs.deploy-dev.result == 'success'" <<<"$prod_if"; then
	fail "workflow: deploy-prod must still require build and deploy-dev to succeed: $prod_if"
elif grep -qF 'needs.supersede' <<<"$prod_if"; then
	fail "workflow: deploy-prod must not depend on the supersede result: $prod_if"
elif ! grep -q 'scripts/deploy-guard.sh' <<<"$prod_job"; then
	fail "workflow: deploy-prod lost its stale-run guard"
else
	ok "workflow: a failed supersede job does not skip deploy-prod; build, deploy-dev and the guard still gate it"
fi

# --- The script ------------------------------------------------------------

if [ ! -x "$script" ]; then
	fail "scripts/supersede.sh is missing or not executable"
	echo "$failures test(s) failed" >&2
	exit 1
fi

reset
run_supersede
expect "an empty list cancels nothing" 0 ""

reset
run_json 101 40 waiting "$OLD" | set_runs
run_supersede
expect "an older waiting run of an old commit is cancelled" 0 "101"
grep -qx "api -X POST repos/$REPO/actions/runs/101/cancel" "$d/calls.log" ||
	fail "the cancel call is not POST repos/$REPO/actions/runs/101/cancel"

reset
run_json "$OWN_ID" "$OWN_NUM" waiting "$OLD" | set_runs
run_supersede
expect "this run is never cancelled, even with a stale commit" 0 ""

reset
# The run number alone would already exclude this run; pin the id check too.
run_json "$OWN_ID" 7 waiting "$OLD" | set_runs
run_supersede
expect "this run is never cancelled, whatever run number the list gives it" 0 ""

reset
run_json 102 41 waiting "$HEAD_SHA" | set_runs
run_supersede
expect "a run of the head of main is never cancelled" 0 ""

reset
{
	run_json 103 51 waiting "$OLD"
	run_json 104 60 waiting "$OLD2"
} | set_runs
run_supersede
expect "a newer run (higher run number) is never cancelled" 0 ""

reset
run_json 105 "$OWN_NUM" waiting "$OLD" | set_runs
run_supersede
expect "a run with this run's number is not older and is never cancelled" 0 ""

reset
# A re-run keeps its run number; a large id does not make a run newer.
run_json 99999999 12 waiting "$OLD" | set_runs
run_supersede
expect "an old run is selected by run number, not by id" 0 "99999999"

reset
n=200
for st in in_progress queued pending requested completed; do
	n=$((n + 1))
	run_json "$n" 30 "$st" "$OLD"
done | set_runs
run_supersede
expect "a run that is not waiting (rolling out, queued, done) is never cancelled" 0 ""

reset
{
	run_json 301 30 waiting "$OLD" main .github/workflows/ci.yml
	run_json 302 30 waiting "$OLD" main .github/workflows/loadtest.yml
} | set_runs
run_supersede
expect "a run of another workflow is never cancelled" 0 ""

reset
{
	run_json 311 30 waiting "$OLD" feature-x
	run_json 312 30 waiting "$OLD" | jq '.head_branch = null'
} | set_runs
run_supersede
expect "a run on another branch is never cancelled" 0 ""

reset
run_json 321 30 waiting "$OLD" main .github/workflows/deploy.yml someone/fork | set_runs
run_supersede
expect "a run of another repository is never cancelled" 0 ""

reset
{
	run_json 331 30 waiting "$OLD"
	run_json 332 31 waiting "$OLD"
	run_json 333 32 waiting "$OLD"
} | set_runs
pending_env "$d/pending-331.json" staging
pending_env "$d/pending-332.json" production staging
echo '[]' >"$d/pending-333.json"
run_supersede
expect "a run waiting for another environment, or for none, is never cancelled" 0 ""

reset
run_json 341 30 waiting "$OLD" | set_runs
run_json 341 30 in_progress "$OLD" >"$d/run-341.json"
run_supersede
expect "a run approved between the list and the cancel is not cancelled" 0 ""

reset
{
	run_json "$OWN_ID" "$OWN_NUM" waiting "$HEAD_SHA"
	run_json 401 44 waiting "$OLD"
	run_json 402 45 waiting "$OLD2"
	run_json 403 46 waiting "$HEAD_SHA"
	run_json 404 47 in_progress "$OLD"
	run_json 405 48 waiting "$OLD" release
	run_json 406 49 waiting "$OLD" main .github/workflows/ci.yml
	run_json 407 70 waiting "$OLD"
} | set_runs
run_supersede
expect "a mixed list cancels exactly the older stale waiting runs" 0 "401 402"

# --- Inputs and API errors: cancel nothing, never block prod ---------------

reset
run_json 501 30 waiting "$OLD" | set_runs
for bad in GITHUB_RUN_ID= GITHUB_RUN_ID=abc GITHUB_RUN_NUMBER= GITHUB_RUN_NUMBER=1x GITHUB_REPOSITORY=; do
	rm -f "$d/cancelled.log" "$d/calls.log"
	run_supersede "$bad"
	if [ "$status" = 0 ] || [ -n "$(cancelled)" ] || [ -s "$d/calls.log" ]; then
		fail "missing or bad input $bad: exit $status, cancelled [$(cancelled)], calls [$(paste -sd';' "$d/calls.log" 2>/dev/null)]"
	fi
done
ok "missing or bad input fails before any API call"

reset
run_json 511 30 waiting "$OLD" | set_runs
echo 3 >"$d/fail-head"
run_supersede
expect "the head of main cannot be read: nothing is cancelled, the job does not fail" 0 ""
grep -q '::warning::' <<<"$out" || fail "an unreadable head of main gives no warning: $out"

reset
run_json 512 30 waiting "$OLD" | set_runs
echo '{"ref":"refs/heads/main","object":{"sha":"","type":"commit"}}' >"$d/head.json"
run_supersede
expect "an empty head of main cancels nothing" 0 ""

reset
run_json 513 30 waiting "$OLD" | set_runs
echo 1 >"$d/fail-runs"
run_supersede
expect "a transient error listing runs is retried" 0 "513"

reset
run_json 514 30 waiting "$OLD" | set_runs
echo 3 >"$d/fail-runs"
run_supersede
expect "a lasting error listing runs cancels nothing, the job does not fail" 0 ""
grep -q '::warning::' <<<"$out" || fail "a failed run list gives no warning: $out"

reset
echo '{"message":"API rate limit exceeded"}' >"$d/runs.json"
run_supersede
expect "an answer without workflow_runs cancels nothing" 0 ""

reset
run_json 523 30 waiting "$OLD" | jq '{workflow_runs: {"523": .}}' >"$d/runs.json"
run_supersede
expect "workflow_runs that is not a list cancels nothing" 0 ""

reset
{
	run_json 521 30 waiting "$OLD"
	echo '{"id": "522", "run_number": 31'
} >"$d/runs.json"
run_supersede
expect "a malformed run list cancels nothing, not even its valid runs" 0 ""

reset
{
	run_json 531 30 waiting "$OLD"
	run_json 532 31 waiting "$OLD"
} | set_runs
echo 3 >"$d/fail-pending-531"
run_supersede
expect "a run whose pending deployments cannot be read is skipped" 0 "532"

reset
{
	run_json 541 30 waiting "$OLD"
	run_json 542 31 waiting "$OLD"
} | set_runs
echo 1 >"$d/fail-cancel-541"
run_supersede
expect "a failed cancel is a warning and the next run is still cancelled" 0 "542"
grep -q '::warning::.*541' <<<"$out" || fail "a failed cancel of 541 gives no warning: $out"

if [ "$failures" -gt 0 ]; then
	echo "$failures test(s) failed" >&2
	exit 1
fi
echo "all supersede tests passed"

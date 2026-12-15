#!/usr/bin/env bash
# Tests for scripts/deploy-guard.sh (#281, `make test-deploy-guard`, CI job
# "chart" runs it too): prod refuses a SHA that is not the head of main.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
guard="$ROOT/scripts/deploy-guard.sh"
a=1111111111111111111111111111111111111111
b=2222222222222222222222222222222222222222

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

[ -x "$guard" ] || fail "scripts/deploy-guard.sh is missing or not executable"

"$guard" "$a" "$a" >/dev/null 2>&1 || fail "the head of main was refused"
echo "ok 1 - the head of main passes"

if out="$("$guard" "$a" "$b" 2>&1)"; then fail "a stale SHA passed"; fi
grep -q 'stale' <<<"$out" || fail "the error does not say the run is stale: $out"
grep -q "$a" <<<"$out" && grep -q "$b" <<<"$out" || fail "the error does not name both SHAs: $out"
echo "ok 2 - a SHA behind main is refused with a stale-run message"

if "$guard" "$a" "" >/dev/null 2>&1; then fail "an empty main head passed (must fail closed)"; fi
if "$guard" "" "$a" >/dev/null 2>&1; then fail "an empty candidate passed"; fi
if "$guard" >/dev/null 2>&1; then fail "no arguments passed"; fi
echo "ok 3 - missing input fails closed"

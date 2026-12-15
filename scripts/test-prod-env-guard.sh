#!/usr/bin/env bash
# Tests for scripts/prod-env-guard.sh and its use in deploy.yml (#296), CI job
# "workflows". Offline: the GitHub API answers are fixtures.
# deploy-prod must refuse, before any AWS access, a run that is not deploy.yml
# on refs/heads/main, and a "production" environment that lets other branches
# in, has no reviewers or lets the person who started the run approve it.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
guard="$ROOT/scripts/prod-env-guard.sh"
workflow="$ROOT/.github/workflows/deploy.yml"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

[ -x "$guard" ] || fail "scripts/prod-env-guard.sh is missing or not executable"

repo=L0nelyG0d/collab-editor
good_ref=refs/heads/main
good_workflow="$repo/.github/workflows/deploy.yml@refs/heads/main"

# environment JSON: $1 = deployment_branch_policy, $2 = protection_rules,
# $3 = can_admins_bypass
env_json() {
	printf '{"name":"production","can_admins_bypass":%s,"deployment_branch_policy":%s,"protection_rules":%s}\n' \
		"${3:-false}" "$1" "$2"
}
custom='{"protected_branches":false,"custom_branch_policies":true}'
reviewers='[{"id":1,"type":"wait_timer","wait_timer":0},{"id":2,"type":"required_reviewers","prevent_self_review":true,"reviewers":[{"type":"User","reviewer":{"login":"a"}}]}]'
only_main='{"total_count":1,"branch_policies":[{"id":1,"name":"main","type":"branch"}]}'

env_json "$custom" "$reviewers" >"$tmp/good-env.json"
printf '%s\n' "$only_main" >"$tmp/good-branches.json"

# run_guard <env file> <branches file> [ref] [workflow_ref] [repository]
run_guard() {
	GITHUB_REF="${3-$good_ref}" GITHUB_WORKFLOW_REF="${4-$good_workflow}" GITHUB_REPOSITORY="${5-$repo}" \
		"$guard" "$1" "$2"
}

# refused <name> <pattern the message must contain> <run_guard args...>
refused() {
	local name="$1" pattern="$2" out
	shift 2
	if out="$(run_guard "$@" 2>&1)"; then fail "$name passed"; fi
	grep -qiE -- "$pattern" <<<"$out" || fail "$name: the error does not mention '$pattern': $out"
}

out="$(run_guard "$tmp/good-env.json" "$tmp/good-branches.json" 2>&1)" || fail "correct settings on main were refused: $out"
echo "ok 1 - deploy.yml on main with main-only branches, reviewers and self-review prevention passes"

refused "a run on another branch" 'refs/heads/feature' "$tmp/good-env.json" "$tmp/good-branches.json" refs/heads/feature
refused "a run on a tag" 'refs/tags/v1' "$tmp/good-env.json" "$tmp/good-branches.json" refs/tags/v1
refused "a pull request ref" 'refs/pull/1/merge' "$tmp/good-env.json" "$tmp/good-branches.json" refs/pull/1/merge
refused "an empty ref" 'ref' "$tmp/good-env.json" "$tmp/good-branches.json" ""
echo "ok 2 - a ref other than refs/heads/main is refused"

refused "another workflow on main" 'other.yml' "$tmp/good-env.json" "$tmp/good-branches.json" \
	"$good_ref" "$repo/.github/workflows/other.yml@refs/heads/main"
refused "deploy.yml from another branch" 'deploy.yml@refs/heads/feature' "$tmp/good-env.json" "$tmp/good-branches.json" \
	"$good_ref" "$repo/.github/workflows/deploy.yml@refs/heads/feature"
refused "deploy.yml of another repository" 'someone/fork' "$tmp/good-env.json" "$tmp/good-branches.json" \
	"$good_ref" "someone/fork/.github/workflows/deploy.yml@refs/heads/main"
refused "an empty workflow ref" 'workflow' "$tmp/good-env.json" "$tmp/good-branches.json" "$good_ref" ""
refused "an empty repository" 'repository' "$tmp/good-env.json" "$tmp/good-branches.json" "$good_ref" "$good_workflow" ""
echo "ok 3 - a workflow other than deploy.yml on main of this repository is refused"

env_json null "$reviewers" >"$tmp/env.json"
refused "deployment_branch_policy null (any branch)" 'deployment branches' "$tmp/env.json" "$tmp/good-branches.json"
env_json '{"protected_branches":true,"custom_branch_policies":false}' "$reviewers" >"$tmp/env.json"
refused "all protected branches" 'deployment branches' "$tmp/env.json" "$tmp/good-branches.json"
for policies in \
	'{"total_count":0,"branch_policies":[]}' \
	'{"total_count":2,"branch_policies":[{"name":"main","type":"branch"},{"name":"dev","type":"branch"}]}' \
	'{"total_count":1,"branch_policies":[{"name":"*","type":"branch"}]}' \
	'{"total_count":1,"branch_policies":[{"name":"ma*","type":"branch"}]}' \
	'{"total_count":1,"branch_policies":[{"name":"main","type":"tag"}]}' \
	'{"total_count":2,"branch_policies":[{"name":"main","type":"branch"},{"name":"main","type":"tag"}]}'; do
	printf '%s\n' "$policies" >"$tmp/branches.json"
	refused "branch policies $policies" 'main' "$tmp/good-env.json" "$tmp/branches.json"
done
echo "ok 4 - deployment branches other than exactly main are refused"

env_json "$custom" '[{"id":1,"type":"wait_timer","wait_timer":5}]' >"$tmp/env.json"
refused "no required reviewers" 'reviewer' "$tmp/env.json" "$tmp/good-branches.json"
env_json "$custom" '[{"id":2,"type":"required_reviewers","prevent_self_review":true,"reviewers":[]}]' >"$tmp/env.json"
refused "required reviewers with nobody in them" 'reviewer' "$tmp/env.json" "$tmp/good-branches.json"
env_json "$custom" '[]' >"$tmp/env.json"
refused "no protection rules" 'reviewer' "$tmp/env.json" "$tmp/good-branches.json"
echo "ok 5 - an environment without required reviewers is refused"

env_json "$custom" '[{"id":2,"type":"required_reviewers","prevent_self_review":false,"reviewers":[{"type":"User"}]}]' >"$tmp/env.json"
refused "prevent_self_review false" 'self-review' "$tmp/env.json" "$tmp/good-branches.json"
env_json "$custom" '[{"id":2,"type":"required_reviewers","reviewers":[{"type":"User"}]}]' >"$tmp/env.json"
refused "prevent_self_review missing" 'self-review' "$tmp/env.json" "$tmp/good-branches.json"
echo "ok 6 - self-review allowed is refused"

env_json "$custom" "$reviewers" true >"$tmp/env.json"
out="$(run_guard "$tmp/env.json" "$tmp/good-branches.json" 2>&1)" || fail "admin bypass on was refused (owner decision): $out"
grep -q '::warning::.*bypass' <<<"$out" || fail "admin bypass on gave no warning: $out"
echo "ok 7 - admin bypass on passes with a warning (owner decision, recorded in _docs/deploy.md)"

printf 'not json\n' >"$tmp/bad.json"
refused "an environment that is not JSON" 'production' "$tmp/bad.json" "$tmp/good-branches.json"
refused "branch policies that are not JSON" 'branch' "$tmp/good-env.json" "$tmp/bad.json"
refused "a missing environment file" 'production' "$tmp/nope.json" "$tmp/good-branches.json"
refused "a missing branch policy file" 'branch' "$tmp/good-env.json" "$tmp/nope.json"
if GITHUB_REF="$good_ref" GITHUB_WORKFLOW_REF="$good_workflow" GITHUB_REPOSITORY="$repo" "$guard" >/dev/null 2>&1; then
	fail "no arguments passed"
fi
echo "ok 8 - missing or unreadable input fails closed"

# deploy.yml: deploy-prod runs the guard on fresh API answers before it gets
# AWS credentials.
job="$(awk '/^  deploy-prod:$/ {on = 1; print; next} on && /^  [A-Za-z0-9_-]+:$/ {exit} on' "$workflow")"
[ -n "$job" ] || fail "deploy.yml has no deploy-prod job"
grep -qE '^      name: production$' <<<"$job" || fail "deploy-prod does not use the production environment"
guard_line="$(grep -n 'scripts/prod-env-guard.sh' <<<"$job" | head -1 | cut -d: -f1)"
aws_line="$(grep -n 'aws-actions/configure-aws-credentials' <<<"$job" | head -1 | cut -d: -f1)"
[ -n "$guard_line" ] || fail "deploy-prod does not run scripts/prod-env-guard.sh"
[ -n "$aws_line" ] || fail "deploy-prod has no configure-aws-credentials step"
[ "$guard_line" -lt "$aws_line" ] || fail "deploy-prod gets AWS credentials before the guard runs"
grep -q 'gh api "repos/$GITHUB_REPOSITORY/environments/production"' <<<"$job" ||
	fail "deploy-prod does not read the production environment"
grep -q 'gh api "repos/$GITHUB_REPOSITORY/environments/production/deployment-branch-policies' <<<"$job" ||
	fail "deploy-prod does not read the deployment branch policies"
echo "ok 9 - deploy-prod runs the guard before it gets AWS credentials"

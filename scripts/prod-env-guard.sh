#!/usr/bin/env bash
# Refuse a production deploy outside deploy.yml on main, or while the
# "production" environment lets other branches in or lets the person who
# started the run approve it (#296). Runs in deploy-prod after the approval
# and before any AWS access. Fails closed on any missing or unreadable input.
#
# Usage: prod-env-guard.sh <environment.json> <branch-policies.json>
#   environment.json      gh api repos/$GITHUB_REPOSITORY/environments/production
#   branch-policies.json  gh api repos/$GITHUB_REPOSITORY/environments/production/deployment-branch-policies
# Reads GITHUB_REPOSITORY, GITHUB_REF and GITHUB_WORKFLOW_REF (set by Actions).
#
# The AWS trust of the prod role checks the ref and the workflow too
# (infra/environments/prod/oidc.tf); this guard says why a run stops, and
# catches settings that drifted. Settings to fix: _docs/deploy.md,
# "Production environment (#296)".
set -euo pipefail

env_file="${1:-}"
branches_file="${2:-}"
repo="${GITHUB_REPOSITORY:-}"
ref="${GITHUB_REF:-}"
workflow_ref="${GITHUB_WORKFLOW_REF:-}"
main=refs/heads/main

refuse() {
	echo "::error::prod-env-guard: $*. Nothing was deployed; see _docs/deploy.md, \"Production environment (#296)\"." >&2
	exit 1
}

[ -n "$repo" ] || refuse "GITHUB_REPOSITORY (the repository) is not set"
[ "$ref" = "$main" ] || refuse "this run is for ref '${ref}', but production deploys only from $main"
expected="$repo/.github/workflows/deploy.yml@$main"
[ "$workflow_ref" = "$expected" ] ||
	refuse "this run comes from workflow '${workflow_ref}', but production deploys only from $expected"

if ! { [ -n "$env_file" ] && [ -r "$env_file" ] && jq -e 'type == "object"' "$env_file" >/dev/null 2>&1; }; then
	refuse "could not read the settings of the production environment"
fi
if ! { [ -n "$branches_file" ] && [ -r "$branches_file" ] &&
	jq -e '.branch_policies | type == "array"' "$branches_file" >/dev/null 2>&1; }; then
	refuse "could not read the deployment branch policies of the production environment"
fi

# Deployment branches: "Selected branches and tags" with exactly the branch
# main. null means any branch; protected_branches means every protected one.
jq -e '.deployment_branch_policy == {"protected_branches": false, "custom_branch_policies": true}' \
	"$env_file" >/dev/null ||
	refuse "the production environment's deployment branches are not 'Selected branches' (policy: $(jq -c '.deployment_branch_policy' "$env_file")); set them to main only"
jq -e '[.branch_policies[] | {name, type: (.type // "branch")}] == [{"name": "main", "type": "branch"}]' \
	"$branches_file" >/dev/null ||
	refuse "the production environment's deployment branches must be exactly the branch main (now: $(jq -c '[.branch_policies[] | "\(.type // "branch"):\(.name)"]' "$branches_file"))"

reviewers='[.protection_rules[]? | select(.type == "required_reviewers")]'
jq -e "$reviewers | any(.reviewers | length > 0)" "$env_file" >/dev/null ||
	refuse "the production environment has no required reviewers, so nothing approved this promotion"
jq -e "$reviewers | all(.prevent_self_review == true)" "$env_file" >/dev/null ||
	refuse "the production environment allows self-review: turn on 'Prevent self-review'"

if jq -e '.can_admins_bypass != false' "$env_file" >/dev/null; then
	echo "::warning::prod-env-guard: admins can bypass the production protection rules (owner decision, _docs/deploy.md)."
fi
echo "prod-env-guard: deploy.yml on $main; production allows only main, needs a reviewer and prevents self-review"

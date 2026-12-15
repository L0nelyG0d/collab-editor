#!/usr/bin/env bash
# Tests for the Deploy workflow's image push (#290, CI job "chart"). Offline:
# docker and aws are stubs, nothing reaches ECR.
#
# Two Deploy runs of the same commit (a manual run and a workflow_run, or a
# re-run) can both find no tag, both build and both push. The ECR tag is
# immutable, so the second push is refused and that run used to fail after a
# full build and scan, skipping its deploys.
#
#   1. a normal push passes
#   2. a push refused because another run already pushed the tag passes and
#      names the digest that will be deployed
#   3. a push that fails while the tag is still missing fails the step
#   4. a push that fails while ECR cannot be read (access, throttling) fails
#   5. the build job is serialised per commit (job-level concurrency group
#      keyed on the SHA, never cancelling a running build), so different
#      commits do not queue behind each other (#281)
#
# The test runs the "Push image" step exactly as written in deploy.yml.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
workflow="$ROOT/.github/workflows/deploy.yml"
sha=0123456789abcdef0123456789abcdef01234567
image="111122223333.dkr.ecr.ap-southeast-2.amazonaws.com/collab-editor:$sha"
digest="sha256:aaaabbbbccccddddeeeeffff0000111122223333444455556666777788889999"

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

command -v yq >/dev/null || fail "yq is needed to read the workflow"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
stubs="$tmp/bin"
mkdir -p "$stubs"

# docker push: STUB_PUSH=ok | immutable | broken
cat >"$stubs/docker" <<'EOF'
#!/usr/bin/env bash
echo "docker $*" >>"$STUB_LOG"
[ "${1:-}" = push ] || { echo "docker stub: unexpected command: $*" >&2; exit 99; }
case "$STUB_PUSH" in
ok) echo "latest: digest: sha256:0000 size: 1234" ;;
immutable)
	echo "tag invalid: The image tag '${2##*:}' already exists in the 'collab-editor' repository and cannot be overwritten because the repository is immutable." >&2
	exit 1 ;;
broken) echo "unexpected EOF" >&2; exit 1 ;;
esac
EOF

# aws ecr describe-images: STUB_DESCRIBE=found | notfound | denied
cat >"$stubs/aws" <<'EOF'
#!/usr/bin/env bash
echo "aws $*" >>"$STUB_LOG"
[ "${1:-} ${2:-}" = "ecr describe-images" ] || { echo "aws stub: unexpected command: $*" >&2; exit 99; }
case "$STUB_DESCRIBE" in
found) echo "$STUB_DIGEST" ;;
notfound)
	echo "An error occurred (ImageNotFoundException) when calling the DescribeImages operation: The image with imageId {imageTag:'x'} does not exist" >&2
	exit 254 ;;
denied)
	echo "An error occurred (AccessDeniedException) when calling the DescribeImages operation: denied" >&2
	exit 254 ;;
esac
EOF
chmod +x "$stubs/docker" "$stubs/aws"

step="$(yq -r '.jobs.build.steps[] | select(.name == "Push image") | .run' "$workflow")"
[ -n "$step" ] && [ "$step" != null ] || fail "deploy.yml has no build step named \"Push image\""
# shellcheck disable=SC2016 # the workflow's literal ${{ }} expressions
step="${step//'${{ steps.ecr.outputs.image }}'/$image}"
# shellcheck disable=SC2016
step="${step//'${{ steps.meta.outputs.sha }}'/$sha}"
# shellcheck disable=SC2016
case "$step" in *'${{'*) fail "the push step uses an expression this test does not know: $step" ;; esac

# run_step <push> <describe>: runs the step like Actions does (bash -e,
# pipefail, from the checkout, workflow env). Output in $out, status in $rc.
run_step() {
	: >"$tmp/log"
	rc=0
	out="$(cd "$ROOT" && env PATH="$stubs:$PATH" STUB_LOG="$tmp/log" STUB_PUSH="$1" STUB_DESCRIBE="$2" \
		STUB_DIGEST="$digest" AWS_REGION=ap-southeast-2 ECR_REPOSITORY=collab-editor \
		bash --noprofile --norc -eo pipefail -c "$step" 2>&1)" || rc=$?
}

run_step ok notfound
[ "$rc" = 0 ] || fail "a normal push failed ($rc): $out"
grep -q "docker push $image" "$tmp/log" || fail "the step did not push $image: $(cat "$tmp/log")"
echo "ok 1 - a normal push passes"

run_step immutable found
[ "$rc" = 0 ] || fail "a push that lost the race to another run of the same commit failed the build ($rc): $out"
grep -q "imageTag=$sha" "$tmp/log" || fail "the step did not ask ECR for tag $sha: $(cat "$tmp/log")"
grep -q -- "--repository-name collab-editor" "$tmp/log" || fail "the step did not ask the collab-editor repository: $(cat "$tmp/log")"
grep -q "$digest" <<<"$out" || fail "the step does not name the digest that will be deployed: $out"
echo "ok 2 - a push refused because another run pushed the tag passes and names its digest"

run_step immutable notfound
[ "$rc" != 0 ] || fail "a failed push passed although the tag is still missing: $out"
grep -q "already exists\|immutable" <<<"$out" || fail "the push error is not shown: $out"
run_step broken notfound
[ "$rc" != 0 ] || fail "a broken push passed although the tag is missing: $out"
echo "ok 3 - a failed push with the tag still missing fails"

run_step broken denied
[ "$rc" != 0 ] || fail "a failed push passed although ECR could not be read: $out"
grep -q AccessDeniedException <<<"$out" || fail "the ECR error is not shown: $out"
echo "ok 4 - a failed push fails when ECR cannot be read"

group="$(yq -r '.jobs.build.concurrency.group' "$workflow")"
cancel="$(yq -r '.jobs.build.concurrency."cancel-in-progress"' "$workflow")"
# The whole string, so a group widened by a fixed prefix or narrowed to one of
# the two SHAs also fails.
# shellcheck disable=SC2016 # the GitHub expression is meant literally
want='deploy-build-${{ github.event.workflow_run.head_sha || github.sha }}'
[ "$group" = "$want" ] || fail "the build job is not serialised per commit (concurrency group: $group, want: $want)"

[ "$cancel" = false ] || fail "the build job's group may cancel a running build (cancel-in-progress: $cancel)"
[ "$(yq -r '.concurrency' "$workflow")" = null ] || fail "a workflow-level concurrency group is back (#281)"
echo "ok 5 - builds of one commit are serialised, other commits are not"

#!/usr/bin/env python3
"""Tests for the gates of the Deploy workflow's build job (#323, CI job "chart").

Offline: runs every `run` step of the build job in deploy.yml as it is
written, in order and with its `if`, against stub gh, aws and docker. The
stub scanner knows which findings an image has and applies the flags it is
called with, so the checks are on what stops a deploy, not on step names.

  - a manual run needs a successful CI push run on main for that commit, and
    stops before any AWS access without one
  - the image in ECR that will be deployed is scanned in every run: newly
    built, reused tag, or pushed by another run of the same commit
  - a CRITICAL finding stops the run with or without a fix, a fixable HIGH
    stops it, an unfixed HIGH does not; a bad build is never pushed

Needs yq, bash and jq.
"""
import json
import os
import pathlib
import re
import subprocess
import tempfile
import unittest

ROOT = pathlib.Path(__file__).resolve().parent.parent
WORKFLOW = ROOT / ".github/workflows/deploy.yml"
SHA = "0123456789abcdef0123456789abcdef01234567"
OTHER = "f" * 40
REPO = "example/collab"

GH = r"""#!/usr/bin/env bash
echo "gh $*" >>"$STUB_DIR/log"
case "$*" in
*"/git/ref/heads/main"*) echo "$STUB_SHA" ;;
*"/actions/workflows/ci.yml/runs"*)
	[ -s "$STUB_DIR/runs.json" ] || { echo "HTTP 503" >&2; exit 1; }
	cat "$STUB_DIR/runs.json" ;;
*) echo "gh stub: unexpected: $*" >&2; exit 99 ;;
esac
"""

# The tag is in ECR when $STUB_DIR/registry exists; it holds the findings of
# the image there. lost-race: another run pushes the tag during our build.
AWS = r"""#!/usr/bin/env bash
echo "aws $*" >>"$STUB_DIR/log"
case "$1 $2" in
"sts get-caller-identity") echo 111122223333 ;;
"ecr get-login-password") echo password ;;
"ecr describe-images")
	[ -e "$STUB_DIR/registry" ] || { echo "An error occurred (ImageNotFoundException)" >&2; exit 254; }
	echo sha256:feed ;;
*) echo "aws stub: unexpected: $*" >&2; exit 99 ;;
esac
"""

DOCKER = r"""#!/usr/bin/env bash
echo "docker $*" >>"$STUB_DIR/log"
case "$1" in
login) cat >/dev/null ;;
build)
	echo "$STUB_BUILT" >"$STUB_DIR/local"
	[ -z "$STUB_LOST_RACE" ] || echo "$STUB_LOST_RACE" >"$STUB_DIR/registry" ;;
push)
	[ ! -e "$STUB_DIR/registry" ] || { echo "tag is immutable" >&2; exit 1; }
	cp "$STUB_DIR/local" "$STUB_DIR/registry" ;;
pull)
	[ -z "$STUB_PULL_FAILS" ] || { echo "pull: access denied" >&2; exit 1; }
	cp "$STUB_DIR/registry" "$STUB_DIR/local" ;;
run)
	[ -z "$STUB_SCANNER_FAILS" ] || { echo "FATAL: no vulnerability DB" >&2; exit 1; }
	# Like trivy: no local image means it asks the registry.
	src="$STUB_DIR/local"; [ -e "$src" ] || src="$STUB_DIR/registry"
	[ "${!#}" = "$STUB_IMAGE" ] || { echo "scans ${!#}, not $STUB_IMAGE" >&2; exit 99; }
	args=" $* "
	code="$(sed -nE 's/.* --exit-code[ =]([0-9]+) .*/\1/p' <<<"$args")"
	severities=",$(sed -nE 's/.* --severity[ =]([A-Z,]+) .*/\1/p' <<<"$args"),"
	for finding in $(cat "$src"); do # for example CRITICAL:unfixed
		[ "$finding" != none ] || continue
		[[ "$severities" == *",${finding%%:*},"* ]] || continue
		[[ "$args" == *" --ignore-unfixed "* && "${finding#*:}" == unfixed ]] && continue
		echo "found $finding"
		exit "${code:-0}"
	done ;;
*) echo "docker stub: unexpected: $*" >&2; exit 99 ;;
esac
"""


def ci_run(**over):
    run = {
        "run_number": 10, "path": ".github/workflows/ci.yml", "event": "push",
        "head_branch": "main", "head_sha": SHA, "status": "completed",
        "conclusion": "success", "head_repository": {"full_name": REPO},
    }
    run.update(over)
    return run


class BuildJob(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        out = subprocess.run(["yq", "-o=json", ".", str(WORKFLOW)], check=True, capture_output=True, text=True)
        cls.workflow = json.loads(out.stdout)
        cls.job = cls.workflow["jobs"]["build"]

    def build(self, event="workflow_run", runs=None, reused=None, built="none", lost_race="",
              pull_fails="", scanner_fails=""):
        """Runs the build job. Returns (passed, log of tool calls, output)."""
        with tempfile.TemporaryDirectory() as tmp:
            tmp = pathlib.Path(tmp)
            (tmp / "bin").mkdir()
            for name, text in (("gh", GH), ("aws", AWS), ("docker", DOCKER)):
                (tmp / "bin" / name).write_text(text)
                (tmp / "bin" / name).chmod(0o755)
            (tmp / "log").touch()
            if runs is not None:
                (tmp / "runs.json").write_text(json.dumps({"workflow_runs": runs}))
            if reused is not None:
                (tmp / "registry").write_text(reused + "\n")
            env = dict(os.environ)
            env.update({k: str(v) for k, v in self.workflow["env"].items()})
            image = f"111122223333.dkr.ecr.{env['AWS_REGION']}.amazonaws.com/{env['ECR_REPOSITORY']}:{SHA}"
            env.update(
                PATH=f"{tmp}/bin:{env['PATH']}", STUB_DIR=str(tmp), STUB_SHA=SHA, STUB_IMAGE=image,
                STUB_BUILT=built, STUB_LOST_RACE=lost_race, STUB_PULL_FAILS=pull_fails,
                STUB_SCANNER_FAILS=scanner_fails, GITHUB_REPOSITORY=REPO, GITHUB_SHA=SHA,
                GITHUB_EVENT_NAME=event, RUNNER_TEMP=str(tmp), GITHUB_ACTIONS="true",
            )
            outputs = {
                "github.event_name": event, "github.token": "token", "github.repository": REPO,
                "github.event.workflow_run.head_sha": SHA if event == "workflow_run" else "",
            }

            def expand(text):
                def value(match):
                    key = match.group(1).strip()
                    self.assertIn(key, outputs, "deploy.yml uses an expression this test does not know")
                    return outputs[key]
                return re.sub(r"\$\{\{(.*?)\}\}", value, str(text))

            output = ""
            for step in self.job["steps"]:
                if "if" in step:
                    match = re.fullmatch(r"([\w.]+) == '(\w+)'", step["if"])
                    self.assertTrue(match, f"unknown condition: {step['if']}")
                    if outputs.get(match.group(1), "") != match.group(2):
                        continue
                if "uses" in step:
                    with open(tmp / "log", "a") as log:
                        log.write(f"uses {step['uses'].split('@')[0]}\n")
                    continue
                github_output = tmp / "github_output"
                github_output.write_text("")
                step_env = dict(env, GITHUB_OUTPUT=str(github_output))
                step_env.update({k: expand(v) for k, v in step.get("env", {}).items()})
                done = subprocess.run(
                    ["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", expand(step["run"])],
                    cwd=ROOT, env=step_env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
                output += f"[{step.get('name')}]\n{done.stdout}"
                self.assertNotIn("stub: unexpected", done.stdout)
                if done.returncode != 0:
                    self.assertFalse(step.get("continue-on-error"), step.get("name"))
                    return False, (tmp / "log").read_text(), output
                for line in github_output.read_text().splitlines():
                    key, _, val = line.partition("=")
                    outputs[f"steps.{step['id']}.outputs.{key}"] = val
            return True, (tmp / "log").read_text(), output

    # The image gate (#11 criterion 6).

    def test_clean_image_is_built_pushed_and_passes(self):
        passed, log, out = self.build()
        self.assertTrue(passed, out)
        self.assertIn("docker push", log)

    def test_clean_reused_image_passes_without_a_build(self):
        passed, log, out = self.build(reused="none")
        self.assertTrue(passed, out)
        self.assertNotIn("docker build", log)
        self.assertNotIn("docker push", log)

    def test_bad_build_is_refused_before_the_push(self):
        for finding in ("CRITICAL:unfixed", "CRITICAL:fixed", "HIGH:fixed", "HIGH:unfixed CRITICAL:unfixed"):
            with self.subTest(finding):
                passed, log, out = self.build(built=finding)
                self.assertFalse(passed, f"a new image with {finding} passed")
                self.assertNotIn("docker push", log)

    def test_bad_reused_image_is_refused(self):
        for finding in ("CRITICAL:unfixed", "CRITICAL:fixed", "HIGH:fixed"):
            with self.subTest(finding):
                passed, _, _ = self.build(reused=finding)
                self.assertFalse(passed, f"a reused image with {finding} passed")

    def test_image_pushed_by_another_run_is_the_one_scanned(self):
        passed, _, _ = self.build(built="none", lost_race="CRITICAL:unfixed")
        self.assertFalse(passed, "the image another run pushed was deployed without a scan")
        passed, _, out = self.build(built="none", lost_race="none")
        self.assertTrue(passed, out)

    def test_unfixed_high_does_not_block(self):
        for where in ({"built": "HIGH:unfixed"}, {"reused": "HIGH:unfixed"}):
            passed, _, out = self.build(**where)
            self.assertTrue(passed, out)

    def test_failed_pull_or_scanner_stops_the_run(self):
        self.assertFalse(self.build(reused="none", pull_fails="1")[0], "a failed pull passed")
        self.assertFalse(self.build(reused="none", scanner_fails="1")[0], "a failed scanner passed")

    # A manual run needs green CI (#11 criterion 9).

    def refused(self, why, runs):
        passed, log, out = self.build(event="workflow_dispatch", runs=runs)
        self.assertFalse(passed, f"a manual run passed with {why}")
        self.assertNotIn("aws ", log, f"AWS was reached with {why}")
        self.assertNotIn("uses aws-actions/configure-aws-credentials", log, f"AWS login with {why}")

    def test_manual_run_with_green_ci_passes(self):
        passed, log, out = self.build(event="workflow_dispatch", runs=[ci_run()])
        self.assertTrue(passed, out)
        self.assertIn("docker push", log)

    def test_manual_run_without_green_ci_is_refused(self):
        self.refused("no CI run", [])
        self.refused("an unreadable answer", None)
        for conclusion in ("failure", "cancelled", "skipped", "timed_out"):
            self.refused(f"CI {conclusion}", [ci_run(conclusion=conclusion)])
        self.refused("CI still running", [ci_run(status="in_progress", conclusion=None)])

    def test_only_a_push_run_of_ci_on_main_for_this_commit_counts(self):
        self.refused("CI of another commit", [ci_run(head_sha=OTHER)])
        self.refused("CI of a pull request", [ci_run(event="pull_request")])
        self.refused("CI of another branch", [ci_run(head_branch="feature")])
        self.refused("another workflow", [ci_run(path=".github/workflows/e2e.yml")])
        self.refused("CI of a fork", [ci_run(head_repository={"full_name": "fork/collab"})])

    def test_the_newest_run_decides(self):
        old, new = ci_run(run_number=10), ci_run(run_number=11, conclusion="failure")
        self.refused("an older green run and a newer failed one", [old, new])
        self.refused("the same in the other order", [new, old])

    def test_the_job_may_read_workflow_runs(self):
        self.assertEqual(self.job["permissions"].get("actions"), "read")


if __name__ == "__main__":
    unittest.main()

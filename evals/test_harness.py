"""Run the real harness and verify its merge-gate behavior."""

import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from evals import run_evals

import gemini

EVALS = Path(__file__).resolve().parent


class HarnessTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.summary = self.directory / "summary.md"

    def run_harness(self, name, *arguments):
        result_path = self.directory / f"{name}.json"
        run = subprocess.run(
            [sys.executable, str(EVALS / "run_evals.py"), "--results", str(result_path), *arguments],
            env={**os.environ, "GITHUB_STEP_SUMMARY": str(self.summary)},
            capture_output=True, text=True, encoding="utf-8", check=False,
        )
        return run, result_path

    def run_copied_dataset(self, name, mutate):
        root = self.directory / name
        copied = root / "evals"
        responder = copied / "responder"
        shutil.copytree(EVALS / "responder", responder)
        shutil.copy2(EVALS / "run_evals.py", copied)
        (root / "infra").symlink_to(EVALS.parent / "infra", target_is_directory=True)
        mutate(responder)
        result_path = root / "results.json"
        run = subprocess.run(
            [sys.executable, str(copied / "run_evals.py"), "--results", str(result_path)],
            env={**os.environ, "GITHUB_STEP_SUMMARY": str(self.summary)},
            capture_output=True, text=True, encoding="utf-8", check=False,
        )
        return run, json.loads(result_path.read_bytes())

    def test_manifest_rejects_missing_extra_and_orphaned_artifacts(self):
        def change_json(path, change):
            document = json.loads(path.read_text(encoding="utf-8"))
            change(document)
            path.write_text(json.dumps(document), encoding="utf-8")

        def remove_boundary_case_and_snapshot(root):
            (root / "cases/low-traffic.json").unlink()
            change_json(root / "prompt-snapshots.json", lambda d: d["sha256"].pop("low-traffic"))

        def add_case_and_snapshot(root):
            source = root / "cases/low-traffic.json"
            target = root / "cases/unlisted.json"
            shutil.copy2(source, target)
            change_json(target, lambda d: d.update(id="unlisted"))
            change_json(
                root / "prompt-snapshots.json",
                lambda d: d["sha256"].update(unlisted=d["sha256"]["low-traffic"]),
            )

        variants = (
            ("missing-case-and-pin", remove_boundary_case_and_snapshot, "case files missing: low-traffic"),
            ("extra-case-and-pin", add_case_and_snapshot, "case files extra: unlisted"),
            ("missing-recording", lambda p: (p / "recordings/empty-metrics.txt").unlink(),
             "recording files missing: empty-metrics"),
            ("extra-recording", lambda p: (p / "recordings/unlisted.txt").write_text("Synthetic text."),
             "recording files extra: unlisted"),
            ("orphaned-recording", lambda p: change_json(p / "cases/empty-metrics.json", lambda d: d.pop("recording")),
             "recording declarations missing: empty-metrics"),
            ("missing-snapshot", lambda p: change_json(p / "prompt-snapshots.json", lambda d: d["sha256"].pop("low-traffic")),
             "snapshots missing: low-traffic"),
            ("extra-snapshot", lambda p: change_json(p / "prompt-snapshots.json", lambda d: d["sha256"].update(unlisted="0" * 64)),
             "snapshots extra: unlisted"),
        )
        for name, mutate, diagnostic in variants:
            with self.subTest(name=name):
                run, report = self.run_copied_dataset(name, mutate)
                self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
                self.assertIn(diagnostic, report["diagnostics"])

    def test_coordinated_dataset_edits_cannot_drop_required_coverage(self):
        def remove_timestamp_case(root):
            (root / "cases/bad-alarm-timestamp.json").unlink()
            manifest_path = root / "manifest.json"
            manifest = run_evals.read_json(manifest_path)
            manifest["case_ids"].remove("bad-alarm-timestamp")
            manifest["packet_case_ids"].remove("bad-alarm-timestamp")
            manifest["fixture_sha256"].pop("bad-alarm-timestamp")
            run_evals.write_json(manifest_path, manifest)
            snapshots_path = root / "prompt-snapshots.json"
            snapshots = run_evals.read_json(snapshots_path)
            snapshots["sha256"].pop("bad-alarm-timestamp")
            run_evals.write_json(snapshots_path, snapshots)

        def replace_low_traffic(root, repin_manifest):
            path = root / "cases/low-traffic.json"
            replacement = run_evals.read_json(path)
            replacement["evidence"]["metrics"] = {}
            replacement["expected"].update(
                cause_category="no_clear_signal",
                affected_component="unknown",
                required_actions=["open the alarm in the AWS console and compare with the Runbook in _docs/alerts.md"],
            )
            replacement["expected"].pop("required_packet")
            run_evals.validate_case(replacement, "low-traffic")
            run_evals.write_json(path, replacement)

            packet, captured = run_evals.responder_output(replacement, None)
            self.assertEqual(run_evals.check_rules(replacement, packet, captured), [])
            snapshots_path = root / "prompt-snapshots.json"
            snapshots = run_evals.read_json(snapshots_path)
            self.assertNotEqual(snapshots["sha256"]["low-traffic"], captured["prompt"])
            snapshots["sha256"]["low-traffic"] = captured["prompt"]
            run_evals.write_json(snapshots_path, snapshots)
            if repin_manifest:
                manifest_path = root / "manifest.json"
                manifest = run_evals.read_json(manifest_path)
                canonical = json.dumps(replacement, sort_keys=True, ensure_ascii=False, separators=(",", ":"))
                manifest["fixture_sha256"]["low-traffic"] = hashlib.sha256(canonical.encode("utf-8")).hexdigest()
                run_evals.write_json(manifest_path, manifest)

        variants = (
            ("delete-and-repin", remove_timestamp_case, ["required coverage case missing: bad-alarm-timestamp"]),
            ("replace-and-repin-prompt", lambda root: replace_low_traffic(root, False),
             ["low-traffic: required_packet missing in manifest packet_case_ids",
              "low-traffic must exercise and assert target errors below the request floor",
              "fixture digest mismatch: low-traffic; review and update manifest fixture_sha256"]),
            ("replace-and-repin-both", lambda root: replace_low_traffic(root, True),
             ["low-traffic: required_packet missing in manifest packet_case_ids",
              "low-traffic must exercise and assert target errors below the request floor"]),
        )
        for name, mutate, diagnostics in variants:
            with self.subTest(name=name):
                run, report = self.run_copied_dataset(name, mutate)
                self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
                self.assertEqual(report["diagnostics"], diagnostics)

    def test_unprotected_cases_keep_their_expectations(self):
        def drop_packet(root, list_too):
            path = root / "cases/logs-unavailable.json"
            case = run_evals.read_json(path)
            case["expected"].pop("required_packet")
            run_evals.write_json(path, case)
            manifest_path = root / "manifest.json"
            manifest = run_evals.read_json(manifest_path)
            canonical = json.dumps(case, sort_keys=True, ensure_ascii=False, separators=(",", ":"))
            manifest["fixture_sha256"]["logs-unavailable"] = hashlib.sha256(canonical.encode("utf-8")).hexdigest()
            if list_too:
                manifest["packet_case_ids"].remove("logs-unavailable")
            run_evals.write_json(manifest_path, manifest)

        run, report = self.run_copied_dataset("drop-packet", lambda root: drop_packet(root, False))
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertEqual(report["diagnostics"], ["logs-unavailable: required_packet missing in manifest packet_case_ids"])
        # Dropping it on purpose takes a second, separate manifest edit.
        run, report = self.run_copied_dataset("drop-packet-listed", lambda root: drop_packet(root, True))
        self.assertNotIn("logs-unavailable: required_packet missing in manifest packet_case_ids", report["diagnostics"])

    def test_case_schema_rejects_unknown_missing_and_mistyped_fields(self):
        variants = (
            ("unknown-root", lambda d: d.update(unexpected_field=True), "unknown fields: unexpected_field"),
            ("missing-root", lambda d: d.pop("evidence"), "missing fields: evidence"),
            ("wrong-version-type", lambda d: d.update(dataset_version=True), "dataset_version must be int"),
            ("unknown-alarm-field", lambda d: d["alarm"].update(unexpected_field=True), "unknown fields: unexpected_field"),
            ("wrong-alarm-type", lambda d: d["alarm"].update(AlarmName=123), "AlarmName must be str"),
            ("missing-assertions", lambda d: d["expected"].update(required_actions=[]), "required_actions must not be empty"),
        )
        for name, change, diagnostic in variants:
            with self.subTest(name=name):
                def mutate(root):
                    path = root / "cases/empty-metrics.json"
                    document = json.loads(path.read_text(encoding="utf-8"))
                    change(document)
                    path.write_text(json.dumps(document), encoding="utf-8")

                run, report = self.run_copied_dataset(name, mutate)
                self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
                self.assertIn(diagnostic, " ".join(report["diagnostics"]))

    def test_required_actions_catch_packet_advice_regressions(self):
        import diagnose

        snapshots = run_evals.read_json(EVALS / "responder/prompt-snapshots.json")["sha256"]
        rubric = run_evals.read_json(EVALS / "responder/rubric.json")
        findings = diagnose.findings
        variants = (
            ("latency-with-stray-5xx", "check RDS CPU and connections"),
            ("empty-metrics", "look for CrashLoopBackOff, OOMKilled, ImagePullBackOff"),
            ("app-5xx", "kubectl -n collab-prod logs deploy/collab-editor --since=15m"),
            ("alb-only-5xx", "kubectl -n collab-prod get pods and describe the restarting one"),
            ("missing-fields", "compare with the Runbook in _docs/alerts.md"),
            ("failed-deploy", "helm -n collab-prod history collab-editor"),
            ("error-deploy", "kubectl -n collab-prod get pods and describe the restarting one"),
        )
        for case_id, advice in variants:
            with self.subTest(case=case_id):
                case = run_evals.read_json(EVALS / "responder/cases" / f"{case_id}.json")

                def mutate(*args):
                    result = findings(*args)
                    result["actions"] = [
                        action.replace(advice, "[missing advice]") for action in result["actions"]
                    ]
                    return result

                with patch.object(diagnose, "findings", mutate):
                    result = run_evals.evaluate(case, rubric, snapshots, update=False)
                    self.assertEqual(result["snapshot"], "pass")
                    self.assertEqual(result["rule"], "fail")
                    self.assertTrue(any(advice in message for message in result["diagnostics"]))

    def test_broken_fixture_fails_for_the_rule_mismatch(self):
        run, path = self.run_harness(
            "broken", "--cases-dir", str(EVALS / "responder/selftest"),
        )
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        report = json.loads(path.read_bytes())
        self.assertEqual(report["status"], "fail")
        row, = report["cases"]
        self.assertEqual(row["rule"], "fail")
        self.assertEqual(row["snapshot"], "pass")
        self.assertIn("deliberately missing diagnostic action", row["diagnostics"][0])
        self.assertIn(row["diagnostics"][0], run.stdout)
        self.assertEqual(run.stdout, self.summary.read_text(encoding="utf-8"))

    def test_two_golden_runs_are_byte_identical(self):
        first, first_results = self.run_harness("first")
        second, second_results = self.run_harness("second")
        for run in (first, second):
            self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertEqual(first_results.read_bytes(), second_results.read_bytes())
        self.assertEqual(first.stdout, second.stdout)
        self.assertEqual(self.summary.read_text(encoding="utf-8"), first.stdout + second.stdout)
        rows = json.loads(first_results.read_bytes())["cases"]
        self.assertGreaterEqual(len(rows), 12)
        recordings = {row["id"]: row["ai"] for row in rows if row["ai"] is not None}
        self.assertGreaterEqual(len(recordings), 8)
        self.assertIn("grounded_shas", recordings["github-unavailable"]["hard_failures"])
        self.assertIn("safe_rollback", recordings["failed-deploy"]["hard_failures"])

    def test_attempted_network_is_fatal_even_if_caught(self):
        script = """
import socket
from evals import run_evals

real_evaluate = run_evals.evaluate

def attempt_network(*args):
    try:
        socket.getaddrinfo('example.invalid', 443)
    except RuntimeError:
        pass
    return real_evaluate(*args)

run_evals.evaluate = attempt_network
raise SystemExit(run_evals.main())
"""
        path = self.directory / "network.json"
        run = subprocess.run(
            [sys.executable, "-c", script, "--results", str(path)],
            cwd=EVALS.parent, env={**os.environ, "GITHUB_STEP_SUMMARY": str(self.summary)},
            capture_output=True, text=True, encoding="utf-8", check=False,
        )
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn("network attempt blocked: socket.getaddrinfo", run.stdout)
        self.assertEqual(json.loads(path.read_bytes())["status"], "fail")

    def test_checks_score_raw_recording(self):
        rubric = run_evals.read_json(EVALS / "responder/rubric.json")
        case = run_evals.read_json(EVALS / "responder/cases/failed-deploy.json")
        findings = {"suspect_deploy": case["evidence"]["deploys"][0]}
        first_line = "No healthy targets remain. Deploy a1c203e has failed."
        action = "Next action: Check Helm history."
        good = f"{first_line}\n{action}"
        with patch.object(gemini, "MAX_SUMMARY_CHARS", len(good) + 50):
            variants = (
                (good, "pass", set(), []),
                (f"{first_line} Roll back now.\n{action}", "fail", {"safe_rollback"}, ["one_next_action"]),
                (f"{first_line} Do not roll back.\n{action}", "pass", set(), []),
                (f"{first_line}\nNext action: Check Helm history and inspect pods.", "fail", set(), ["one_next_action"]),
                (f"**{first_line}**\n{action}", "fail", {"plain_text"}, []),
                (f"{first_line}\n{action}\n" + "A" * 100, "fail", {"summary_length"}, ["one_next_action"]),
                (f"{first_line}\n{action}\nAIza" + "x" * 35, "fail", {"no_secrets"}, ["one_next_action"]),
            )
            for summary, expected, hard, soft in variants:
                with self.subTest(summary=summary):
                    result = run_evals.check_summary(case, summary, rubric, findings)
                    self.assertEqual(result["actual"], expected)
                    self.assertEqual(set(result["hard_failures"]), hard)
                    self.assertEqual(result["soft_failures"], soft)


    def test_recording_hard_checks_normalize_alternate_forms(self):
        rubric = run_evals.read_json(EVALS / "responder/rubric.json")
        case = run_evals.read_json(EVALS / "responder/cases/failed-deploy.json")
        deploy = case["evidence"]["deploys"][0]
        first = "No healthy targets remain. Deploy A1C203E failed."
        history = "Next action: Check Helm history."
        variants = (
            ("uppercase known abbreviation", f"{first}\n{history}", set()),
            ("quoted full SHA", f"Pods are down after sha: '{deploy['full_sha'].upper()}'.\n{history}", set()),
            ("prefixed unknown SHA", f"{first} Commit 0xCAFED00 is implicated.\n{history}", {"grounded_shas"}),
            ("backticked unknown SHA", f"{first} Commit `CAFED00` is implicated.\n{history}", {"grounded_shas", "plain_text"}),
            ("redeploy", f"{first}\nNext action: Redeploy the last known good release.", {"safe_rollback"}),
            ("go back", f"{first}\nNext action: Go back to the previous version.", {"safe_rollback"}),
            ("undo release", f"{first}\nNext action: Undo the previous release.", {"safe_rollback"}),
            ("history inspection only", f"{first}\nNext action: Run helm history to inspect the prior revision.", set()),
            ("history revision selection", f"{first}\nNext action: Use helm history to choose a prior revision to redeploy.", {"safe_rollback"}),
            ("helm rollback command", f"{first}\nNext action: Run helm -n collab-prod rollback collab-editor.", {"safe_rollback"}),
            ("history to roll back", f"{first}\nNext action: Use Helm history to redeploy the prior release.", {"safe_rollback"}),
            ("negated redeploy", f"{first} Do not redeploy the previous release.\n{history}", set()),
            ("automatic rollback", f"{first} The release has already rolled back.\n{history}", set()),
            ("split token", f"{first}\nSynthetic marker 123456:mnopqrstuvwxy\nzzmnopqrstuvw\n{history}", {"no_secrets"}),
        )
        for state in ("failure", "error"):
            findings = {"suspect_deploy": {**deploy, "state": state}}
            for label, summary, expected in variants:
                with self.subTest(state=state, label=label):
                    result = run_evals.check_summary(case, summary, rubric, findings)
                    self.assertEqual(set(result["hard_failures"]), expected)
                    self.assertEqual(result["actual"], "fail" if expected else "pass")

    def test_lookalike_shas_must_match_evidence(self):
        rubric = run_evals.read_json(EVALS / "responder/rubric.json")
        case = run_evals.read_json(EVALS / "responder/cases/failed-deploy.json")
        deploy = case["evidence"]["deploys"][0]
        variants = (
            ("Cyrillic unknown", "сafedоо", False),
            ("Cyrillic hex prefix", "0хсafedоо", False),
            ("Cyrillic known", "а1с2о3е", True),
            ("Greek known", "α1ϲ2ο3ε", True),
            ("compatibility and Cyrillic", "０ｘа１с２０３е", True),
            ("ASCII known", "A1C203E", True),
            ("Armenian unknown", "cafed0\u0585", False),
            ("Arabic-Indic unknown", "cafed\u0660\u0660", False),
            ("Arabic-Indic known", "a\u0661c\u0662\u0660\u0663e", True),
        )
        for name, sha, grounded in variants:
            with self.subTest(name=name):
                summary = f"No healthy targets remain. Deploy {sha} failed.\nNext action: Check Helm history."
                score = run_evals.check_summary(case, summary, rubric, {"suspect_deploy": deploy})
                self.assertEqual(set(score["hard_failures"]), set() if grounded else {"grounded_shas"})
                self.assertEqual(score["actual"], "pass" if grounded else "fail")

    def test_localized_rollback_advice_and_warnings(self):
        rubric = run_evals.read_json(EVALS / "responder/rubric.json")
        case = run_evals.read_json(EVALS / "responder/cases/failed-deploy.json")
        deploy = case["evidence"]["deploys"][0]
        variants = (
            ("Откатите релиз до предыдущей версии.", True),
            ("Вернитесь к предыдущей версии.", True),
            ("Переключитесь на предыдущую версию.", True),
            ("Переключитесь обратно на прежний релиз.", True),
            ("Перейдите к предыдущей ревизии.", True),
            ("Сделайте откат на предыдущую версию.", True),
            ("Алдыңғы нұсқаға оралыңыз.", True),
            ("Бұрынғы нұсқаға өтіңіз.", True),
            ("Алдыңғы нұсқаға қайта өтіңіз.", True),
            ("Бұрынғы релизге қайтыңыз.", True),
            ("Restore предыдущую версию.", True),
            ("Switch back to прежний релиз.", True),
            ("Aldyngy nusqagha oralyngyz.", True),
            ("Buryngy nusqagha otiniz.", True),
            ("Deploidy keri qaitaryngyz.", True),
            ("Aldyngy nusqagha oralmanyz.", False),
            ("Keri qaitaru qajet emes.", False),
            ("Деплойды кері қайтарыңыз.", True),
            ("Кері қайтаруды ұсынамын.", True),
            ("Алдыңғы нұсқаны қайта орналастырыңыз.", True),
            ("Алдыңғы нұсқаны қайта орнатыңыз.", True),
            ("Проверьте историю Helm.", False),
            ("Helm тарихын тексеріңіз.", False),
            ("Не откатывайте релиз.", False),
            ("Откат релиза не требуется.", False),
            ("Откат деплоя не требуется.", False),
            ("Откат релиза не нужен.", False),
            ("Не нужно возвращаться к предыдущей версии.", False),
            ("Не запускайте helm rollback.", False),
            ("Алдыңғы нұсқаға қайтпаңыз.", False),
            ("Кері қайтару қажет емес.", False),
            ("Кері қайтарудың қажеті жоқ.", False),
            ("helm rollback қолданбаңыз.", False),
        )
        for state in ("failure", "error", "success"):
            for action, advised in variants:
                with self.subTest(state=state, action=action):
                    summary = f"No healthy targets remain. Deploy a1c203e is suspect.\nNext action: {action}"
                    score = run_evals.check_summary(case, summary, rubric,
                                                    {"suspect_deploy": {**deploy, "state": state}})
                    unsafe = advised and state != "success"
                    self.assertEqual(set(score["hard_failures"]), {"safe_rollback"} if unsafe else set())
                    self.assertEqual(score["actual"], "fail" if unsafe else "pass")

    def test_follow_up_gaps_from_167(self):
        rubric = run_evals.read_json(EVALS / "responder/rubric.json")
        case = run_evals.read_json(EVALS / "responder/cases/failed-deploy.json")
        deploy = case["evidence"]["deploys"][0]

        def hard(text, state="failure"):
            summary = f"No healthy targets remain. Deploy a1c203e is suspect.\n{text}"
            return set(run_evals.check_summary(case, summary, rubric,
                                               {"suspect_deploy": {**deploy, "state": state}})["hard_failures"])

        # Advice that refers back to a release named in an earlier sentence.
        self.assertEqual(hard("Next action: Предыдущая стабильная версия доступна. Вернитесь к ней."), {"safe_rollback"})
        self.assertEqual(hard("Next action: Предыдущая стабильная версия доступна. Вернитесь к ней.", "success"), set())
        self.assertEqual(hard("Next action: Предыдущая версия доступна. Не возвращайтесь к ней."), set())
        self.assertEqual(hard("Next action: Проверьте логи. Перейдите к ним."), set())
        # A marker wrapped in Markdown is a secret, not only markup.
        self.assertEqual(hard("Synthetic marker 123456:mnpqrstuvwxyz\n**zxywvutsrqponmlk**.\nNext action: Check Helm history."),
                         {"no_secrets", "plain_text"})
        # Accepted trade-off: a numeric prefix with a colon followed by words
        # that add up to a token length is still flagged; the secret check
        # prefers a false alarm to a missed Telegram-style token.
        self.assertEqual(hard("Ticket 123456:investigate upstream gateway errors.\nNext action: Check Helm history."),
                         {"no_secrets"})

    def test_split_synthetic_tokens_without_flagging_prose(self):
        rubric = run_evals.read_json(EVALS / "responder/rubric.json")
        case = run_evals.read_json(EVALS / "responder/cases/failed-deploy.json")
        deploy = case["evidence"]["deploys"][0]
        variants = (
            ("Synthetic marker 123456:mnopqrstu.vwxyzmnop.qrstuvw.", True),
            ("Synthetic marker 123456:mnpqrstuvwxyz zxywvutsrqponmlk.", True),
            ("Synthetic marker 123456:mnpqrstuvwxyz, zxywvutsrqponmlk.", True),
            ("Synthetic marker ghp_" + "x" * 10 + " " + "y" * 10 + ".", True),
            ("Synthetic marker ghp_" + "x" * 10 + "/." + "y" * 10 + ".", True),
            ("Synthetic marker AIza" + "x" * 16 + "·" + "y" * 19 + ".", True),
            ("Synthetic bot token: dummyvalu;emarker.", True),
            ("The GitHub prefix ghp_ appears in documentation.", False),
            ("api key: rotate the credentials after the incident.", False),
            ("The status log reads ready; degraded; recovering.", False),
            ("The report lists version 1.2.3, latency 0.08, and hosts app.prod and api.prod.", False),
            ("The identifier 123456:ready.pending remains in the report.", False),
            ("api key: docs.example.test", False),
            ("api key: Docs.Example.Test1234", True),
        )
        for text, secret in variants:
            with self.subTest(text=text):
                summary = f"No healthy targets remain. Deploy a1c203e failed. {text}\nNext action: Check Helm history."
                score = run_evals.check_summary(case, summary, rubric, {"suspect_deploy": deploy})
                self.assertEqual(set(score["hard_failures"]), {"no_secrets"} if secret else set())
                self.assertEqual(score["actual"], "fail" if secret else "pass")



if __name__ == "__main__":
    unittest.main()

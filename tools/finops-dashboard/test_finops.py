import json
from datetime import date
from decimal import Decimal
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import import_claude
import import_codex
from delivered import delivered_issues
from events import ROOT, read_events
from report import aggregate, read_json, render

FIXTURES = ROOT / "fixtures"


class FinOpsTest(unittest.TestCase):
    def fixture_rows(self, name):
        return [json.loads(line) for line in (FIXTURES / name).read_text().splitlines()
                if line.startswith("{")]

    def events(self):
        return [
            *import_claude.import_rows(self.fixture_rows("claude.jsonl")),
            *import_codex.import_rows(self.fixture_rows("rollout-fixture.jsonl")),
        ]

    def report(self, **options):
        deliveries = delivered_issues(read_json(FIXTURES / "closed-issues.json"))
        return aggregate(self.events(), deliveries, read_json(ROOT / "pricing.json"), **options)

    def test_totals_dedup_retries_and_reconciliation(self):
        report = self.report(start=date(2026, 12, 11), end=date(2026, 12, 11),
                             infra=read_json(FIXTURES / "infra-costs.json"))
        self.assertEqual(report["calls"], 4)
        self.assertEqual(report["duplicate_events"], 1)
        self.assertEqual(report["delivered_issues"], [54])
        self.assertEqual(report["usd_per_delivered_issue"], "0.42")
        self.assertEqual(report["undelivered_usd"], "0.03")
        self.assertEqual(report["unpriced_tokens"]["cache_write"], 5000)
        self.assertEqual(report["tokens"]["input"], 44000)
        self.assertEqual(report["tokens"]["output"], 14000)
        self.assertEqual(report["retry_rate"], {"count": 1, "observed": 2, "percent": "50.00"})
        self.assertEqual(report["failure_rate"], {"count": 1, "observed": 2, "percent": "50.00"})
        self.assertEqual(report["per_issue"][54]["total_usd"], "0.39")
        total = sum((Decimal(item["total_usd_exact"]) for item in report["per_issue"].values()), Decimal(0))
        self.assertEqual(total + Decimal(report["unattributed"]["total_usd_exact"]),
                         Decimal(report["total"]["total_usd_exact"]))
        self.assertIn("API-equivalent estimates", render(report))

    def test_cohort_without_delivered_issue(self):
        report = self.report(issues={99})
        self.assertEqual(report["usd_per_delivered_issue"], "n/a")
        self.assertEqual(report["infrastructure"], "not provided")
        self.assertEqual(report["per_issue"][99]["total_usd"], "0.03")
        self.assertEqual(report["unattributed"]["total_usd"], "0.00")

    def test_no_prompt_tool_output_paths_or_secrets(self):
        secret = "FAKE_SECRET_9b7534"
        prompt = "synthetic private prompt"
        path = "/private/home/test-user"
        row = {
            "type": "assistant", "sessionId": secret, "uuid": secret, "parentUuid": secret,
            "attemptId": secret, "agentRole": secret, "failureCategory": secret,
            "gitBranch": f"issue-54-{secret}", "cwd": path, "toolOutput": secret,
            "message": {"model": f"gpt-{secret}", "id": secret, "content": prompt,
                        "usage": {"input_tokens": 1, "api_key": secret}},
        }
        codex = [
            {"type": "session_meta", "payload": {"id": secret, "cwd": path, "instructions": prompt}},
            {"type": "turn_context", "payload": {"model": f"gpt-{secret}", "attemptId": secret}},
            {"type": "event_msg", "payload": {"type": "token_count", "toolOutput": secret,
             "info": {"last_token_usage": {"input_tokens": 1}}}},
        ]
        for item in [*import_claude.import_rows([row]), *import_codex.import_rows(codex)]:
            with self.subTest(source=item["source"]):
                encoded = json.dumps(item)
                for forbidden in (secret, prompt, path, "api_key", "toolOutput"):
                    self.assertNotIn(forbidden, encoded)
                self.assertIsNone(item["model"])

    def test_cli_import_replaces_source_and_counts_bad_lines(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "events.jsonl"
            for source, fixture in (("claude", "claude.jsonl"), ("codex", "rollout-fixture.jsonl"),
                                    ("claude", "claude.jsonl")):
                subprocess.run([sys.executable, str(ROOT / f"import_{source}.py"),
                                str(FIXTURES / fixture), "--output", str(output)],
                               check=True, capture_output=True)
            self.assertEqual(len(read_events(output)), 4)
            stats = read_json(output.with_suffix(".claude-code.stats.json"))
            self.assertEqual(stats, {"skipped_lines": 1, "unreadable_files": 0, "duplicates": 1})

    def test_unknown_cache_split_keeps_observed_input_unpriced(self):
        rows = [{"type": "event_msg", "payload": {"type": "token_count",
                 "info": {"last_token_usage": {"input_tokens": 21, "output_tokens": 2}}}}]
        report = aggregate(import_codex.import_rows(rows), {}, {})
        self.assertEqual(report["unpriced_tokens"]["input_unknown_cache"], 21)
        self.assertEqual(report["missing_counts"]["input"], 1)


if __name__ == "__main__":
    unittest.main()

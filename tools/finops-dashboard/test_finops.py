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
                self.assertEqual(item["model"], "invalid")

    def test_rejects_untrusted_fields_in_both_importers(self):
        samples = (
            "sk-proj-finops-canary", "98765432101234567890",
            "synthetic private prompt", "/Users/fixture/private", "<b>finops-canary</b>",
        )
        fields = {
            "model": "model", "sessionId": "session_id", "parentId": "parent_id",
            "attemptId": "attempt_id", "gitBranch": "issue", "agentRole": "agent_role",
            "provider": "provider", "retryReason": "retry_reason",
            "failureCategory": "failure_category", "outcome": "outcome", "timestamp": "timestamp",
        }
        for field, output_field in fields.items():
            for sample in samples:
                value = sample
                if field == "model" and sample.isdigit():
                    value = f"gpt-{sample}"
                if field == "gitBranch" and sample.isdigit():
                    value = f"issue-{sample}-fixture"
                for item in self.untrusted_events(field, value):
                    with self.subTest(field=field, sample=sample, source=item["source"]):
                        self.assertEqual(item[output_field], "invalid")
                        self.assertNotIn(sample, json.dumps(item))

    def untrusted_events(self, field, value):
        valid_id = "abcdef0123456789"
        claude = {
            "type": "assistant", "sessionId": valid_id, "timestamp": "2026-12-11T12:00:00Z",
            "message": {"id": valid_id, "model": "claude-sonnet-4-6", "usage": {"input_tokens": 1}},
        }
        meta = {"id": valid_id, "model_provider": "openai"}
        turn = {"model": "gpt-5.4"}
        tokens = {"type": "event_msg", "timestamp": "2026-12-11T12:00:00Z", "payload": {
            "type": "token_count", "info": {"last_token_usage": {"input_tokens": 1}},
        }}
        if field == "model":
            claude["message"]["model"] = turn["model"] = value
        elif field == "sessionId":
            claude[field] = meta["id"] = value
        elif field == "parentId":
            claude["parentUuid"] = meta[field] = value
        elif field == "gitBranch":
            claude[field] = value
            meta["git"] = {"branch": value}
        elif field == "provider":
            claude[field] = meta["model_provider"] = value
        elif field == "timestamp":
            claude[field] = tokens[field] = value
        else:
            claude[field] = turn[field] = value
        codex = [{"type": "session_meta", "payload": meta},
                 {"type": "turn_context", "payload": turn}, tokens]
        return [*import_claude.import_rows([claude]), *import_codex.import_rows(codex)]

    def test_generated_files_exclude_model_canaries(self):
        # Synthetic credentials, assembled from public prefixes and dummy data.
        canaries = (
            "glpat-" + "qa" * 10,
            "ghp_" + "qa" * 18,
            "github_pat_" + "qa" * 30,
            "sk-" + "qa" * 16,
            "AIza" + "qa" * 17 + "q",
            "AKIA" + "QA" * 8,
            "xoxb-" + "000-000-" + "qa" * 12,
            ".".join(("eyJhbGciOiJIUzI1NiJ9", "eyJzdWIiOiJmaXh0dXJlIn0", "qa" * 22)),
            "000000001:" + "qa" * 17 + "q",
            "r6mfk2zs4t7p9q3x8n5v",
            "gpt-5.4-8xk7p3q2r9m4v6",
            "98765432101234567890",
        )
        models = (*canaries[:-1], f"gpt-{canaries[-1]}")
        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory)
            claude = out / "claude.jsonl"
            codex = out / "rollout.jsonl"
            claude_rows = []
            codex_rows = []
            for index, model in enumerate(models):
                stamp = f"2026-12-11T12:00:{index:02d}Z"
                claude_rows.append({"type": "assistant", "timestamp": stamp, "message": {
                    "id": f"{index:016x}", "model": model, "usage": {"input_tokens": 1},
                }})
                codex_rows.extend([
                    {"type": "turn_context", "payload": {"model": model}},
                    {"type": "event_msg", "timestamp": stamp, "payload": {
                        "type": "token_count", "info": {"last_token_usage": {
                            "input_tokens": 1, "cached_input_tokens": 0,
                        }},
                    }},
                ])
            for path, rows in ((claude, claude_rows), (codex, codex_rows)):
                path.write_text("".join(json.dumps(row) + "\n" for row in rows))
            events = out / "events.jsonl"
            for importer, source in (("import_claude.py", claude), ("import_codex.py", codex)):
                subprocess.run([sys.executable, str(ROOT / importer), str(source),
                                "--output", str(events)], check=True, capture_output=True)
            subprocess.run([sys.executable, str(ROOT / "report.py"), "--events", str(events),
                            "--closed-issues", str(FIXTURES / "closed-issues.json"),
                            "--out", str(out)], check=True, capture_output=True)
            for path in (events, out / "report.html", out / "report.json"):
                contents = path.read_text()
                for index, canary in enumerate(canaries):
                    with self.subTest(file=path.name, canary=index):
                        self.assertFalse(canary in contents)
            normalized = read_events(events)
            self.assertEqual(len(normalized), 2 * len(models))
            for row in normalized:
                self.assertEqual(row["model"], "invalid")
            report = read_json(out / "report.json")
            self.assertEqual(report["rejected_fields"], 2 * len(models))
            self.assertEqual(report["unpriced_tokens"]["input"], 2 * len(models))
            self.assertEqual({row["model"] for row in report["by_model_source"]}, {"invalid"})

    def test_accepts_supported_model_families(self):
        models = (
            "claude-opus-4-5-20251101", "claude-sonnet-4-6", "claude-haiku-4-5",
            "claude-fable-5", "claude-mythos-5", "gpt-5.4-mini", "gpt-5.3-codex-spark",
            "o1", "o3-mini", "o4-mini", "gemini-2.5-flash", "codex-mini-latest",
        )
        for model in models:
            for item in self.untrusted_events("model", model):
                with self.subTest(model=model, source=item["source"]):
                    self.assertEqual(item["model"], model)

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

    def test_import_keeps_valid_records_after_nested_and_oversized_lines(self):
        nested = '{"padding":' + '[' * 10_000 + '0' + ']' * 10_000 + '}'
        oversized = json.dumps({"padding": "x" * (1024 * 1024 + 256)})
        claude = (FIXTURES / "claude.jsonl").read_text().splitlines()
        codex = (FIXTURES / "rollout-fixture.jsonl").read_text().splitlines()
        cases = (
            ("claude", "claude-code", claude[:1], claude[2:3]),
            ("codex", "codex", codex[:3], codex[4:]),
        )
        for importer, source, before, after in cases:
            for bad_lines in ((oversized,), (nested, oversized)):
                with self.subTest(importer=importer, bad_lines=len(bad_lines)), tempfile.TemporaryDirectory() as directory:
                    out = Path(directory)
                    fixture = out / "input.jsonl"
                    events = out / "events.jsonl"
                    fixture.write_text("\n".join([*before, *bad_lines, *after]) + "\n")
                    result = subprocess.run([sys.executable, str(ROOT / f"import_{importer}.py"),
                                             str(fixture), "--output", str(events)],
                                            capture_output=True, text=True)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(len(read_events(events)), 2)
                    stats = read_json(events.with_suffix(f".{source}.stats.json"))
                    self.assertEqual(stats["skipped_lines"], len(bad_lines))
                    subprocess.run([sys.executable, str(ROOT / "report.py"), "--events", str(events),
                                    "--closed-issues", str(FIXTURES / "closed-issues.json"),
                                    "--out", str(out)], check=True)
                    report = read_json(out / "report.json")
                    self.assertEqual(report["import_stats"][source]["skipped_lines"], len(bad_lines))
                    self.assertIn(f"<td>Skipped input lines</td><td>{len(bad_lines)}</td>",
                                  (out / "report.html").read_text())

    def test_cli_import_counts_bare_cr_at_eof_toward_line_limit(self):
        limit = 1024 * 1024
        importers = (
            ("claude", "claude-code", "claude.jsonl", 0),
            ("codex", "codex", "rollout-fixture.jsonl", 2),
        )
        for importer, source, fixture, record_index in importers:
            record = (FIXTURES / fixture).read_bytes().splitlines()[record_index]
            for ending, skipped in ((b"\n", 0), (b"\r\n", 0), (b"\r", 1)):
                with self.subTest(importer=importer, ending=ending), tempfile.TemporaryDirectory() as directory:
                    input_path = Path(directory) / "input.jsonl"
                    events = Path(directory) / "events.jsonl"
                    input_path.write_bytes(record.ljust(limit) + ending)
                    subprocess.run([sys.executable, str(ROOT / f"import_{importer}.py"),
                                    str(input_path), "--output", str(events)],
                                   check=True, capture_output=True)
                    stats = read_json(events.with_suffix(f".{source}.stats.json"))
                    self.assertEqual(stats["skipped_lines"], skipped)
                    self.assertEqual(len(read_events(events)), 1 - skipped)

    def test_unknown_cache_split_keeps_observed_input_unpriced(self):
        rows = [{"type": "event_msg", "payload": {"type": "token_count",
                 "info": {"last_token_usage": {"input_tokens": 21, "output_tokens": 2}}}}]
        report = aggregate(import_codex.import_rows(rows), {}, {})
        self.assertEqual(report["unpriced_tokens"]["input_unknown_cache"], 21)
        self.assertEqual(report["missing_counts"]["input"], 1)


if __name__ == "__main__":
    unittest.main()

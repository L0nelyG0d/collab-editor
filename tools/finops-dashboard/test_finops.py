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

    def test_shared_import_corroborates_branch_issues(self):
        export = read_json(FIXTURES / "closed-issues.json")
        # The repository still lists a reopened issue with historical closure evidence.
        export[0]["data"]["repository"]["issues"]["nodes"][0]["closedAt"] = None
        self.assertNotIn(54, delivered_issues(export))
        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory)
            metadata = out / "repository-issues.json"
            metadata.write_text(json.dumps(export))
            events = out / "events.jsonl"
            cases = (
                ("claude", "claude-code", "claude.jsonl", "main"),
                ("codex", "codex", "rollout-fixture.jsonl", "issue-99-other"),
            )
            for importer, source, fixture, branch in cases:
                input_path = out / f"{importer}.jsonl"
                input_path.write_text((FIXTURES / fixture).read_text().replace(
                    json.dumps(branch), '"issue-9999-synthetic-missing"'))
                subprocess.run([sys.executable, str(ROOT / f"import_{importer}.py"),
                                str(input_path), "--output", str(events),
                                "--repository-issues", str(metadata)], check=True, capture_output=True)
                imported = [item for item in read_events(events) if item["source"] == source]
                self.assertEqual([(item["issue"], item["rejected_fields"]) for item in imported],
                                 [(54, 0), ("invalid", 1)])
            report = aggregate(read_events(events), delivered_issues(export), read_json(ROOT / "pricing.json"))
            self.assertEqual(set(report["per_issue"]), {54})
            self.assertGreater(Decimal(report["unattributed"]["total_usd_exact"]), 0)

    def test_cli_reports_invalid_repository_export_on_one_line(self):
        importers = (("claude", "claude.jsonl"), ("codex", "rollout-fixture.jsonl"))
        cases = (
            (b"", "export is empty"),
            (b"[]", "export contains no pages"),
            (b"{", "invalid JSON"),
            (b"{}", "expected a GitHub issue export"),
            (b'{"data":{"repository":{"issues":{"nodes":{}}}}}', "expected a list of GitHub issues"),
            (b'{"data":{"repository":{"issues":{"nodes":[null]}}}}', "GitHub export must contain positive integer issue numbers"),
            (b"\xff", "export must use UTF-8"),
            (None, "cannot read export"),
        )
        for importer, fixture in importers:
            for payload, error in cases:
                with self.subTest(importer=importer, error=error), tempfile.TemporaryDirectory() as directory:
                    out = Path(directory)
                    metadata = out / "repository-issues.json"
                    if payload is not None:
                        metadata.write_bytes(payload)
                    events = out / "events.jsonl"
                    result = subprocess.run([sys.executable, str(ROOT / f"import_{importer}.py"),
                                             str(FIXTURES / fixture), "--output", str(events),
                                             "--repository-issues", str(metadata)], capture_output=True, text=True)
                    self.assertEqual(result.returncode, 2, result.stderr)
                    self.assertEqual(result.stdout, "")
                    self.assertEqual(len(result.stderr.splitlines()), 1, result.stderr)
                    self.assertIn(f"--repository-issues: {error}", result.stderr)
                    self.assertEqual(list(out.glob("events*")), [])

    def test_model_snapshot_dates_are_calendar_dates(self):
        cases = (
            ("gpt-5.4-2025-13-45", False),
            ("gpt-5.4-2025-02-29", False),
            ("gpt-5.4-2024-02-29", True),
            ("claude-opus-4-5-20250229", False),
            ("claude-opus-4-5-20240229", True),
            ("gemini-2.5-flash-preview-04-31", False),
            ("gemini-2.5-flash-preview-02-29", True),
        )
        for model, valid in cases:
            for item in self.untrusted_events("model", model):
                with self.subTest(model=model, source=item["source"]):
                    self.assertEqual(item["model"], model if valid else "invalid")
                    self.assertEqual(item["rejected_fields"], 0 if valid else 1)

    def test_uuid_with_long_digit_run_is_still_rejected(self):
        cases = (
            ("abcdef01-2345-6789-abcd-a12345678901", True),
            ("abcdef01-2345-6789-abcd-123456789012", False),
            ("a1234567890123bc", False),
        )
        for value, valid in cases:
            for field, output in (("sessionId", "session_id"), ("parentId", "parent_id"),
                                  ("attemptId", "attempt_id")):
                for item in self.untrusted_events(field, value):
                    with self.subTest(value=value, field=field, source=item["source"]):
                        if valid:
                            self.assertRegex(item[output], r"^[0-9a-f]{64}$")
                        else:
                            self.assertEqual(item[output], "invalid")
                        self.assertEqual(item["rejected_fields"], 0 if valid else 1)
                        self.assertNotIn(value, json.dumps(item))

    def test_rejects_invalid_pricing_before_aggregation(self):
        for rate in ("-0.01", "NaN", "Infinity", "-Infinity", float("nan"), float("inf")):
            with self.subTest(rate=rate):
                pricing = {"gpt-5.4": {"provider": "openai", "input": rate}}
                with self.assertRaisesRegex(ValueError, "pricing rate for input must be a finite nonnegative number"):
                    aggregate([], {}, pricing)

    def test_cli_validates_pricing_magnitude_before_writing_reports(self):
        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory)
            events = out / "events.jsonl"
            event = next(item for item in self.events() if item["model"] == "gpt-5.4")
            event["tokens"]["input"] = 10 ** 16
            events.write_text(json.dumps(event) + "\n")
            pricing = out / "pricing.json"
            cmd = [sys.executable, str(ROOT / "report.py"),
                   "--events", str(events), "--closed-issues", str(FIXTURES / "closed-issues.json"),
                   "--pricing", str(pricing), "--out", str(out)]
            for raw in ('"1e309"', "1e309", '"-1e309"', "-1e309"):
                with self.subTest(raw=raw):
                    pricing.write_text('{"gpt-5.4":{"provider":"openai","input":' + raw + '}}')
                    result = subprocess.run(cmd, capture_output=True, text=True)
                    self.assertEqual(result.returncode, 2, result.stderr)
                    self.assertEqual(len(result.stderr.splitlines()), 1, result.stderr)
                    expected = "must be a finite nonnegative number" if "-" in raw else "is too large"
                    self.assertIn(f"pricing rate for input {expected}", result.stderr)
                    self.assertFalse((out / "report.json").exists())
                    self.assertFalse((out / "report.html").exists())

            pricing.write_text('{"gpt-5.4":{"provider":"openai","input":"1e20"}}')
            subprocess.run(cmd, check=True, capture_output=True)
            report = read_json(out / "report.json")
            self.assertEqual(report["total"]["total_usd"], "1" + "0" * 30 + ".00")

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

    def test_cli_import_measures_raw_bytes_and_line_endings(self):
        limit = 1024 * 1024
        importers = (
            ("claude", "claude-code", "claude.jsonl", 0),
            ("codex", "codex", "rollout-fixture.jsonl", 2),
        )
        for importer, source, fixture, record_index in importers:
            record = (FIXTURES / fixture).read_bytes().splitlines()[record_index]
            multibyte = json.dumps({**json.loads(record), "padding": "é" * 512},
                                  ensure_ascii=False).encode("utf-8")
            self.assertLess(len(multibyte.ljust(limit + 1).decode("utf-8")), limit)
            cases = (
                ("exact LF", record.ljust(limit) + b"\n", 0),
                ("exact CRLF", record.ljust(limit) + b"\r\n", 0),
                ("bare CR at EOF", record.ljust(limit) + b"\r", 1),
                ("extra CR before CRLF", record.ljust(limit) + b"\r\r\n", 1),
                ("multibyte exact", multibyte.ljust(limit) + b"\n", 0),
                ("multibyte oversized", multibyte.ljust(limit + 1) + b"\n", 1),
            )
            for case, line, skipped in cases:
                with self.subTest(importer=importer, case=case), tempfile.TemporaryDirectory() as directory:
                    input_path = Path(directory) / "input.jsonl"
                    events = Path(directory) / "events.jsonl"
                    input_path.write_bytes(line)
                    subprocess.run([sys.executable, str(ROOT / f"import_{importer}.py"),
                                    str(input_path), "--output", str(events)],
                                   check=True, capture_output=True)
                    stats = read_json(events.with_suffix(f".{source}.stats.json"))
                    self.assertEqual(stats["skipped_lines"], skipped)
                    self.assertEqual(len(read_events(events)), 1 - skipped)

    def test_totals_keep_every_cent_at_maximum_rates(self):
        base = next(item for item in self.events() if item["model"] == "gpt-5.4")
        events = []
        for index in range(128):
            event = json.loads(json.dumps(base))
            event["event_id"] = f"synthetic-cents-{index}"
            event["tokens"] = {kind: 0 for kind in event["tokens"]}
            event["tokens"]["input"] = 10 ** 16
            event["tokens"]["output"] = 1
            events.append(event)
        pricing = {"gpt-5.4": {"provider": "openai", "input": "1E20", "output": "10000"}}
        report = aggregate(events, {}, pricing)
        # 128 events of 10^30 dollars of input plus one cent of output each.
        exact = str(128 * 10 ** 30 + 1) + ".28"
        self.assertEqual(report["total"]["total_usd_exact"], exact)
        self.assertEqual(report["total"]["total_usd"], exact)
        one = aggregate(events[:1], {}, pricing)
        self.assertEqual(one["total"]["total_usd"], "1" + "0" * 30 + ".01")

    def test_totals_that_cannot_stay_exact_are_rejected(self):
        event = next(item for item in self.events() if item["model"] == "gpt-5.4")
        event["tokens"] = {kind: 0 for kind in event["tokens"]}
        event["tokens"]["input"] = 3
        pricing = {"gpt-5.4": {"provider": "openai", "input": "1." + "0" * 1000 + "1"}}
        with self.assertRaisesRegex(ValueError, "cost totals need more than 1000 digits to stay exact"):
            aggregate([event], {}, pricing)

    def test_rejects_wrong_shaped_pricing_on_one_line(self):
        shapes = ("null", "[]", '"rates"', "1", '{"gpt-5.4":null}', '{"gpt-5.4":[]}', '{"gpt-5.4":"1"}')
        for raw in shapes:
            with self.subTest(raw=raw):
                with self.assertRaisesRegex(ValueError, "pricing (file|entry)"):
                    aggregate([], {}, json.loads(raw))
        with tempfile.TemporaryDirectory() as directory:
            out = Path(directory)
            events = out / "events.jsonl"
            events.write_text("".join(json.dumps(item) + "\n" for item in self.events()))
            pricing = out / "pricing.json"
            cmd = [sys.executable, str(ROOT / "report.py"),
                   "--events", str(events), "--closed-issues", str(FIXTURES / "closed-issues.json"),
                   "--pricing", str(pricing), "--out", str(out)]
            for raw in shapes:
                with self.subTest(cli=raw):
                    pricing.write_text(raw)
                    result = subprocess.run(cmd, capture_output=True, text=True)
                    self.assertEqual(result.returncode, 2, result.stderr)
                    self.assertEqual(len(result.stderr.splitlines()), 1, result.stderr)
                    self.assertNotIn("Traceback", result.stderr)
                    self.assertFalse((out / "report.json").exists())
            pricing.write_text('{"gpt-5.4":{"provider":"openai","input":null}}')
            subprocess.run(cmd, check=True, capture_output=True)
            self.assertGreater(read_json(out / "report.json")["unpriced_tokens"]["input"], 0)

    def test_unknown_cache_split_keeps_observed_input_unpriced(self):
        rows = [{"type": "event_msg", "payload": {"type": "token_count",
                 "info": {"last_token_usage": {"input_tokens": 21, "output_tokens": 2}}}}]
        report = aggregate(import_codex.import_rows(rows), {}, {})
        self.assertEqual(report["unpriced_tokens"]["input_unknown_cache"], 21)
        self.assertEqual(report["missing_counts"]["input"], 1)


if __name__ == "__main__":
    unittest.main()

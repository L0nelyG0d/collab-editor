"""AI On-Call Responder: evidence collection, deterministic diagnosis (golden cases), Gemini summary, handler flow."""

import dataclasses
import io
import json
import os
import sys
import unittest
import urllib.error
from datetime import datetime, timezone
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))

import diagnose  # noqa: E402
import evidence  # noqa: E402
import gemini  # noqa: E402
import handler as handler_module  # noqa: E402
from alarm import alarms_from_event  # noqa: E402

FIXTURES = Path(__file__).resolve().parent / "fixtures"
ALARM_TIME = datetime(2026, 12, 10, 20, 15, tzinfo=timezone.utc)
GEMINI_KEY = "AIza-SECRET-GEMINI-KEY"
TOKEN = "123456:SECRET-TOKEN-VALUE"


class FakeResponse:
    def __init__(self, body):
        self._body = json.dumps(body).encode()

    def read(self):
        return self._body

    def __enter__(self):
        return self

    def __exit__(self, *args):
        return False


class FakeCloudWatch:
    def __init__(self, values):
        self.values = values
        self.request = None

    def get_metric_data(self, **request):
        self.request = request
        return {"MetricDataResults": [{"Id": key, "Values": value} for key, value in self.values.items()]}


def github_opener(routes, calls=None):
    def opener(request, timeout):
        if calls is not None:
            calls.append(request.full_url)
        assert request.get_method() == "GET", "GitHub access must stay read-only"
        for fragment, body in routes.items():
            if fragment in request.full_url:
                if isinstance(body, Exception):
                    raise body
                return FakeResponse(body)
        raise urllib.error.HTTPError(request.full_url, 404, "not found", {}, io.BytesIO(b"{}"))

    return opener


COMMITS = [
    {"sha": "a1b2c3d4e5f6", "commit": {"message": "Limit documents per user\n\nRefs #33", "author": {"name": "Ali", "date": "2026-12-10T20:00:00Z"}}},
    {"sha": "0f0f0f0f0f0f", "commit": {"message": "Merge #52", "author": {"name": "Damir", "date": "2026-12-10T18:00:00Z"}}},
]
DEPLOYMENTS = [
    # Newest first, as the GitHub API returns them.
    {"id": 3, "sha": "c3c3c3c3c3c3"},  # waited for approval, then failed: never reached production
    {"id": 2, "sha": "a1b2c3d4e5f6"},  # approved at 20:02, 13 minutes before the alarm
    {"id": 1, "sha": "0f0f0f0f0f0f"},  # the previous production release
]
STATUSES = {
    3: [{"state": "failure", "created_at": "2026-12-10T20:11:00Z"},  # rejected: failed without ever starting
        {"state": "waiting", "created_at": "2026-12-10T20:10:00Z"}],
    2: [{"state": "success", "created_at": "2026-12-10T20:05:00Z", "log_url": "https://github.com/x/y/actions/runs/2"},
        {"state": "in_progress", "created_at": "2026-12-10T20:02:00Z"},
        {"state": "waiting", "created_at": "2026-12-10T17:00:00Z"}],
    1: [{"state": "inactive", "created_at": "2026-12-10T20:05:00Z"},
        {"state": "success", "created_at": "2026-12-09T12:00:00Z"},
        {"state": "in_progress", "created_at": "2026-12-09T11:58:00Z"}],
}
DEPLOY = {"sha": "a1b2c3d", "full_sha": "a1b2c3d4e5f6", "state": "success", "started_at": "2026-12-10T20:02:00Z",
          "url": "https://github.com/x/y/actions/runs/2"}
COMPARE = {"files": [{"filename": "backend/documents.go", "additions": 40, "deletions": 3}]}
GITHUB_ROUTES = {
    "/deployments?environment=production": DEPLOYMENTS,
    "/deployments/3/statuses": STATUSES[3],
    "/deployments/2/statuses": STATUSES[2],
    "/deployments/1/statuses": STATUSES[1],
    "/commits?sha=main": COMMITS,
    "/compare/0f0f0f0f0f0f...a1b2c3d4e5f6": COMPARE,
}
CONFIG = {"alb_dimension": "app/collab/123", "target_group_dimension": "targetgroup/tg/456",
          "github_repo": "L0nelyG0d/collab-editor"}


def make_evidence(metrics, deploys=(), commits=()):
    found = evidence.Evidence(metrics=metrics)
    found.deploys = list(deploys)
    found.commits = list(commits)
    return found


class CollectTest(unittest.TestCase):
    def test_collects_metrics_commits_deploys_and_files_read_only(self):
        cloudwatch = FakeCloudWatch({"requests": [100, 120], "target5xx": [0, 30], "healthy": [1, 1]})
        calls = []
        opener = github_opener(GITHUB_ROUTES, calls)
        found = evidence.collect(ALARM_TIME, CONFIG, cloudwatch=cloudwatch, opener=opener)
        self.assertEqual(found.metrics["target5xx"], [0, 30])
        self.assertEqual(found.commits[0]["sha"], "a1b2c3d")
        self.assertEqual(found.commits[0]["message"], "Limit documents per user")
        # The run waiting for approval is not a production deploy; the approved one starts
        # when its job really ran (in_progress), not when the run was created.
        self.assertEqual([d["sha"] for d in found.deploys], ["a1b2c3d", "0f0f0f0"])
        self.assertEqual(found.deploys[0]["started_at"], "2026-12-10T20:02:00Z")
        self.assertEqual(found.deploys[0]["state"], "success")
        self.assertEqual(found.diff_label, "deploy 0f0f0f0..a1b2c3d")
        self.assertEqual(found.changed_files, ["backend/documents.go (+40 -3)"])
        self.assertEqual(found.errors, [])
        ids = [query["Id"] for query in cloudwatch.request["MetricDataQueries"]]
        self.assertEqual(ids, ["requests", "target5xx", "elb5xx", "p95", "healthy", "unhealthy"])
        self.assertEqual(cloudwatch.request["StartTime"], datetime(2026, 12, 10, 20, 0, tzinfo=timezone.utc))
        self.assertEqual(cloudwatch.request["EndTime"], ALARM_TIME)
        self.assertEqual((cloudwatch.request["EndTime"] - cloudwatch.request["StartTime"]).total_seconds(), 900)
        self.assertTrue(all(url.startswith("https://api.github.com/repos/L0nelyG0d/collab-editor/") for url in calls))

    def test_metrics_window_aligns_fractional_alarm_time_to_whole_minutes(self):
        alarm_time = evidence.parse_time("2026-12-10T20:15:37.123+0000")
        cloudwatch = FakeCloudWatch({})

        evidence.alb_metrics(alarm_time, CONFIG, cloudwatch)

        self.assertEqual(cloudwatch.request["StartTime"], datetime(2026, 12, 10, 20, 0, tzinfo=timezone.utc))
        self.assertEqual(cloudwatch.request["EndTime"], ALARM_TIME)

    def test_a_failing_source_is_recorded_and_the_rest_still_works(self):
        class Broken:
            def get_metric_data(self, **_):
                raise RuntimeError("AccessDenied")

        opener = github_opener({"/commits?sha=main": COMMITS, "/deployments?": urllib.error.URLError("down")})
        found = evidence.collect(ALARM_TIME, CONFIG, cloudwatch=Broken(), opener=opener)
        self.assertEqual(found.metrics, {})
        self.assertEqual(len(found.commits), 2)
        self.assertIn("metrics: RuntimeError", found.errors)
        self.assertIn("deploys: URLError", found.errors)
        self.assertIn("diff: GitHub HTTP 404", found.errors)

    def test_without_deploys_the_newest_commit_is_shown_and_labelled(self):
        routes = {"/deployments?": [], "/commits?sha=main": COMMITS, "/commits/a1b2c3d4e5f6": COMPARE}
        found = evidence.collect(ALARM_TIME, {"github_repo": "o/r", "alb_dimension": "", "target_group_dimension": ""},
                                 cloudwatch=FakeCloudWatch({}), opener=github_opener(routes))
        self.assertEqual(found.diff_label, "newest commit a1b2c3d (no production deploy found)")
        self.assertEqual(found.changed_files, ["backend/documents.go (+40 -3)"])

    def test_time_formats_of_cloudwatch_and_github(self):
        self.assertEqual(evidence.parse_time("2026-12-10T20:15:00.123+0000").minute, 15)
        self.assertEqual(evidence.parse_time("2026-12-10T20:02:00Z").minute, 2)


class GoldenDiagnosisTest(unittest.TestCase):
    """Deterministic golden cases: same evidence, same diagnosis, every time."""

    CASES = [
        ("prod down after a deploy", "collab-editor-prod-down",
         {"healthy": [1, 0, 0], "elb5xx": [0, 40, 50], "requests": [100, 90, 90]},
         [DEPLOY], "No healthy target", "all routes", True),
        # #369: the canary fires before the ALB metrics show the outage.
        ("canary down while the late ALB metrics still look healthy", "collab-editor-prod-canary-down",
         {"healthy": [1, 1, 1], "requests": [100, 90, 90]},
         [], "public /healthz does not answer 200", "all routes", False),
        ("silent canary is not diagnosed as an outage", "collab-editor-prod-canary-silent",
         {"healthy": [1, 1], "target5xx": [3], "requests": [100, 90]},
         [], "not an outage by itself", "monitoring only", False),
        ("app errors without a deploy", "collab-editor-prod-5xx-rate",
         {"healthy": [1, 1], "target5xx": [10, 20], "elb5xx": [0, 1], "requests": [200, 200]},
         [], "application returns 5xx (30 of 400", "API routes", False),
        ("load balancer errors only", "collab-editor-prod-5xx-rate",
         {"healthy": [1, 1], "target5xx": [0, 0], "elb5xx": [5, 9], "requests": [100, 100]},
         [], "load balancer returns 5xx (14", "all routes", False),
        ("slow responses", "collab-editor-prod-latency-p95",
         {"healthy": [1, 1], "p95": [0.4, 1.8, 2.25], "requests": [100, 100]},
         [], "p95 up to 2.25s", "API routes", False),
        ("slow responses with one stray 5xx stay a latency diagnosis", "collab-editor-prod-latency-p95",
         {"healthy": [1, 1], "p95": [3.0], "target5xx": [1], "requests": [1500]},
         [], "p95 up to 3.00s", "API routes", False),
        ("latency alarm without datapoints", "collab-editor-prod-latency-p95", {}, [], "no latency datapoints", "API routes", False),
        ("unknown alarm, no signal", "collab-editor-prod-something-else", {}, [], "No clear signal", "unknown", False),
    ]

    def test_golden_cases(self):
        for name, alarm_name, metrics, deploys, cause, endpoint, suspect in self.CASES:
            with self.subTest(name):
                result = diagnose.findings(alarm_name, ALARM_TIME, make_evidence(metrics, deploys))
                self.assertIn(cause, result["cause"])
                self.assertIn(endpoint, result["endpoint"])
                self.assertEqual(result["suspect_deploy"] is not None, suspect)
                if suspect:
                    self.assertIn("helm -n collab-prod rollback collab-editor", result["actions"][0])

    def test_a_failed_deploy_is_not_rolled_back_again(self):
        for state in ("failure", "error"):
            result = diagnose.findings("collab-editor-prod-5xx-rate", ALARM_TIME,
                                       make_evidence({"target5xx": [5], "requests": [50]}, [{**DEPLOY, "state": state}]))
            self.assertIsNotNone(result["suspect_deploy"])
            self.assertNotIn("helm -n collab-prod rollback", result["actions"][0])
            self.assertIn("helm -n collab-prod history collab-editor", result["actions"][0])
            self.assertIn(state, result["actions"][0])

    def test_an_old_or_later_deploy_is_not_suspected(self):
        old = [{**DEPLOY, "started_at": "2026-12-10T18:00:00Z"}]
        later = [{**DEPLOY, "started_at": "2026-12-10T20:30:00Z"}]
        for deploys in (old, later):
            result = diagnose.findings("collab-editor-prod-down", ALARM_TIME, make_evidence({"healthy": [0]}, deploys))
            self.assertIsNone(result["suspect_deploy"])

    def test_packet_lists_cause_numbers_deploy_commit_and_steps(self):
        found = make_evidence({"requests": [100, 100], "target5xx": [10, 20], "elb5xx": [0, 0], "p95": [0.5], "healthy": [1, 1]},
                              [DEPLOY], [{"sha": "a1b2c3d", "message": "Limit documents per user", "author": "Ali"}])
        found.diff_label = "deploy 0f0f0f0..a1b2c3d"
        found.changed_files = ["backend/documents.go (+40 -3)"]
        found.errors = ["deploys: URLError"]
        result = diagnose.findings("collab-editor-prod-5xx-rate", ALARM_TIME, found)
        text = diagnose.format_packet(result, found, "Deploy a1b2c3d broke document creation.")
        for expected in ("🩺 Diagnosis (read-only)", "AI summary:", "Deploy a1b2c3d broke",
                         "Suspected cause:", "requests 200, target 5xx 30, ALB 5xx 0, p95 max 0.50s, healthy min 1",
                         "Last production deploy: a1b2c3d success, started 2026-12-10T20:02:00Z",
                         "Newest commit on main: a1b2c3d Limit documents per user (Ali)",
                         "Changed in deploy 0f0f0f0..a1b2c3d: backend/documents.go", "rollback",
                         "Unavailable: deploys: URLError"):
            self.assertIn(expected, text)

    def test_only_the_canary_packet_says_that_the_alb_numbers_lag(self):
        evidence = make_evidence({"healthy": [1, 1], "requests": [100, 90]}, [])
        for alarm_name, lags in (("collab-editor-prod-canary-down", True), ("collab-editor-prod-down", False)):
            with self.subTest(alarm_name):
                result = diagnose.findings(alarm_name, ALARM_TIME, evidence)
                self.assertEqual("lag about 3 minutes" in diagnose.format_packet(result, evidence, None), lags)

    def test_packet_without_ai_summary(self):
        found = make_evidence({})
        text = diagnose.format_packet(diagnose.findings("x", ALARM_TIME, found), found, None)
        self.assertNotIn("AI summary", text)


class GeminiTest(unittest.TestCase):
    ARGS = ({"name": "collab-editor-prod-down"}, {"cause": "No healthy target"}, {"metrics_last_15_min": {}})

    def test_summary_uses_the_header_key_and_returns_text(self):
        seen = {}

        def opener(request, timeout):
            seen["url"] = request.full_url
            seen["headers"] = {k.lower(): v for k, v in request.header_items()}
            seen["body"] = json.loads(request.data)
            return FakeResponse({"candidates": [{"content": {"parts": [{"text": "Root cause: deploy a1b2c3d.\n"}]}}]})

        text = gemini.summarize(GEMINI_KEY, "gemini-flash-latest", *self.ARGS, opener=opener)
        self.assertEqual(text, "Root cause: deploy a1b2c3d.")
        self.assertIn("models/gemini-flash-latest:generateContent", seen["url"])
        self.assertNotIn(GEMINI_KEY, seen["url"])
        self.assertEqual(seen["headers"]["x-goog-api-key"], GEMINI_KEY)
        prompt = seen["body"]["contents"][0]["parts"][0]["text"]
        self.assertIn("collab-editor-prod-down", prompt)
        self.assertNotIn(TOKEN, prompt)

    def test_no_key_means_no_call(self):
        def opener(request, timeout):
            raise AssertionError("called without a key")

        self.assertIsNone(gemini.summarize("", "m", *self.ARGS, opener=opener))

    def test_failures_and_empty_answers_return_none(self):
        def failing(request, timeout):
            raise urllib.error.HTTPError(request.full_url, 429, "quota", {}, io.BytesIO(b"{}"))

        self.assertIsNone(gemini.summarize(GEMINI_KEY, "m", *self.ARGS, opener=failing))
        for body in ({}, {"candidates": []}, {"candidates": [{"content": {"parts": [{"text": "  "}]}}]}):
            self.assertIsNone(gemini.summarize(GEMINI_KEY, "m", *self.ARGS, opener=lambda r, timeout, b=body: FakeResponse(b)))

    def test_long_summary_is_cut(self):
        opener = lambda r, timeout: FakeResponse({"candidates": [{"content": {"parts": [{"text": "x" * 5000}]}}]})  # noqa: E731
        self.assertEqual(len(gemini.summarize(GEMINI_KEY, "m", *self.ARGS, opener=opener)), gemini.MAX_SUMMARY_CHARS)


class HandlerFlowTest(unittest.TestCase):
    def setUp(self):
        os.environ["SECRET_ID"] = "collab-editor-prod/oncall"
        os.environ.pop("DIAGNOSIS", None)
        self.sent = []

    def secret(self, _):
        return {"telegram_bot_token": TOKEN, "telegram_chat_id": "-100123", "gemini_api_key": GEMINI_KEY}

    def sender(self, token, chat_id, text, reply_to=None):
        self.sent.append({"text": text, "reply_to": reply_to})
        return 41 + len(self.sent)

    def event(self, *names):
        return {"Records": [{"Sns": {"Message": (FIXTURES / name).read_text()}} for name in names]}

    def test_alarm_is_paged_first_then_diagnosis_replies_to_it(self):
        handler_module.handler(self.event("alarm.json"), secret_loader=self.secret, sender=self.sender,
                               packet=lambda alarm, secret: "🩺 Diagnosis (read-only)\nSuspected cause: test")
        self.assertEqual(len(self.sent), 2)
        self.assertIn("ALERT", self.sent[0]["text"])
        self.assertIsNone(self.sent[0]["reply_to"])
        self.assertEqual(self.sent[1]["reply_to"], 42)
        self.assertIn("Diagnosis", self.sent[1]["text"])

    def test_all_pages_are_sent_before_either_diagnosis(self):
        event = self.event("alarm.json", "alarm.json")
        for record, name in zip(event["Records"], ("first-alarm", "second-alarm")):
            alarm = json.loads(record["Sns"]["Message"])
            alarm["AlarmName"] = name
            record["Sns"]["Message"] = json.dumps(alarm)

        calls = []
        page_ids = iter((42, 73))

        def sender(token, chat_id, text, reply_to=None):
            if reply_to is None:
                message_id = next(page_ids)
                calls.append(("page", message_id))
                return message_id
            calls.append(("reply", text, reply_to))

        def packet(alarm, secret):
            calls.append(("diagnose", alarm.name))
            return alarm.name

        result = handler_module.handler(event, secret_loader=self.secret, sender=sender, packet=packet)

        self.assertEqual(result, {"sent": 2})
        self.assertEqual(calls, [
            ("page", 42), ("page", 73),
            ("diagnose", "first-alarm"), ("reply", "first-alarm", 42),
            ("diagnose", "second-alarm"), ("reply", "second-alarm", 73),
        ])

    def test_recovery_has_no_diagnosis(self):
        handler_module.handler(self.event("ok.json"), secret_loader=self.secret, sender=self.sender,
                               packet=lambda alarm, secret: self.fail("diagnosis for OK"))
        self.assertEqual(len(self.sent), 1)

    def test_a_failing_diagnosis_still_pages_and_reports_it(self):
        def broken_collect(alarm_time, config):
            raise RuntimeError("boom")

        [alarm] = alarms_from_event(self.event("alarm.json"))
        text = handler_module.diagnostic_packet(alarm, self.secret(None), collect=broken_collect)
        self.assertIn("Diagnosis unavailable (RuntimeError)", text)

    def test_missing_alarm_time_is_disclosed_in_the_packet(self):
        # #107: without StateChangeTime the window is anchored to processing time; say so.
        [alarm] = alarms_from_event(self.event("alarm.json"))
        windows = []

        def collect(alarm_time, config):
            windows.append(alarm_time)
            return evidence.Evidence()

        no_ai = lambda *args: None  # noqa: E731
        text = handler_module.diagnostic_packet(alarm, self.secret(None), collect=collect, summarize=no_ai)
        self.assertNotIn("processing time", text)

        alarm = dataclasses.replace(alarm, time="")
        text = handler_module.diagnostic_packet(alarm, self.secret(None), collect=collect, summarize=no_ai)
        self.assertIn("Alarm time missing: the metric window ends at processing time", text)
        self.assertLess(abs((windows[-1] - datetime.now(timezone.utc)).total_seconds()), 60)

    def test_full_packet_with_fakes_never_contains_secrets(self):
        os.environ.update(ALB_DIMENSION="app/collab/1", TARGET_GROUP_DIMENSION="targetgroup/tg/2", GITHUB_REPO="L0nelyG0d/collab-editor")
        [alarm] = alarms_from_event(self.event("alarm.json"))
        cloudwatch = FakeCloudWatch({"requests": [100, 100], "target5xx": [10, 20], "healthy": [1, 1]})
        opener = github_opener(GITHUB_ROUTES)
        prompts = []

        def summarize(key, model, *args):
            prompts.append(json.dumps(args, default=str))
            return "Deploy a1b2c3d is the likely cause."

        text = handler_module.diagnostic_packet(
            alarm, self.secret(None),
            collect=lambda t, c: evidence.collect(t, c, cloudwatch=cloudwatch, opener=opener),
            summarize=summarize,
        )
        self.assertIn("AI summary:", text)
        self.assertIn("Last production deploy: a1b2c3d", text)
        self.assertIn("rollback", text)
        for secret in (TOKEN, GEMINI_KEY):
            self.assertNotIn(secret, text)
            self.assertNotIn(secret, prompts[0])

    def test_diagnosis_reply_failure_does_not_fail_the_page(self):
        from telegram import TelegramError

        def sender(token, chat_id, text, reply_to=None):
            if reply_to is not None:
                raise TelegramError("Telegram HTTP 400: message is too long")
            return 7

        with self.assertLogs(level="ERROR"):
            result = handler_module.handler(self.event("alarm.json"), secret_loader=self.secret, sender=sender,
                                            packet=lambda alarm, secret: "packet")
        self.assertEqual(result, {"sent": 1})

    def test_any_error_after_the_page_never_fails_the_invocation(self):
        def sender(token, chat_id, text, reply_to=None):
            if reply_to is not None:
                raise ValueError("unexpected")
            return 7

        def packet(alarm, secret):
            return "packet"

        with self.assertLogs(level="ERROR"):
            self.assertEqual(handler_module.handler(self.event("alarm.json"), secret_loader=self.secret, sender=sender,
                                                    packet=packet), {"sent": 1})

    def test_diagnosis_is_skipped_when_the_lambda_is_running_out_of_time(self):
        class Context:
            def __init__(self, seconds):
                self.seconds = seconds

            def get_remaining_time_in_millis(self):
                return int(self.seconds * 1000)

        def packet(alarm, secret):
            raise AssertionError("diagnosis started without time")

        with self.assertLogs(level="WARNING"):
            handler_module.handler(self.event("alarm.json"), Context(30), secret_loader=self.secret, sender=self.sender,
                                   packet=packet)
        self.assertEqual(len(self.sent), 1)

        self.sent.clear()
        handler_module.handler(self.event("alarm.json"), Context(110), secret_loader=self.secret, sender=self.sender,
                               packet=lambda alarm, secret: "packet")
        self.assertEqual(len(self.sent), 2)


if __name__ == "__main__":
    unittest.main()

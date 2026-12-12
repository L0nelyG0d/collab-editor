"""#118: recent production app logs from Grafana Cloud Loki as bounded, non-sensitive evidence."""

import base64
import io
import json
import os
import sys
import unittest
import urllib.error
import urllib.parse
from datetime import datetime, timezone
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))

import diagnose  # noqa: E402
import evidence  # noqa: E402
import handler as handler_module  # noqa: E402
from alarm import alarms_from_event  # noqa: E402

FIXTURES = Path(__file__).resolve().parent / "fixtures"
ALARM_TIME = datetime(2026, 12, 10, 20, 15, tzinfo=timezone.utc)
LOKI_TOKEN = "glc_SECRET-LOKI-READ-TOKEN-0123456789"
PARAMETER = "/collab-editor-prod/oncall/loki-read-token"
CONFIG = {"loki_url": "https://logs-prod-004.grafana.net", "loki_user": "123456", "loki_token_parameter": PARAMETER}
TRACE_A = "4bf92f3577b34da6a3ce929d0e0e4736"
TRACE_B = "0af7651916cd43dd8448eb211c80319c"


def line(**fields):
    return json.dumps(fields)


LINES = [
    line(time="2026-12-10T20:14:00Z", level="ERROR", msg="http request", method="POST", route="POST /api/documents",
         status=500, duration_ms=12.5, request_id="r1", trace_id=TRACE_A, user_id=7),
    line(time="2026-12-10T20:13:00Z", level="ERROR", msg="http request", method="POST", route="POST /api/documents",
         status=500, duration_ms=9.1, request_id="r2", trace_id=TRACE_B, user_id=8),
    line(time="2026-12-10T20:12:00Z", level="ERROR", msg="create document",
         error="pq: duplicate key value violates unique constraint; password=hunter2", trace_id=TRACE_A),
    line(time="2026-12-10T20:11:00Z", level="ERROR", msg="http request", route="GET /api/documents/{id}",
         status=503, trace_id="not-a-trace-id; DROP TABLE"),
    "plain text line with a cookie=session-abc",
]
LOKI_BODY = {"status": "success", "data": {"resultType": "streams", "result": [
    {"stream": {"namespace": "collab-prod", "container": "app"}, "values": [[str(i), text] for i, text in enumerate(LINES)]},
]}}


class FakeResponse:
    def __init__(self, body):
        self._body = json.dumps(body).encode()

    def read(self, *args):
        return self._body

    def __enter__(self):
        return self

    def __exit__(self, *args):
        return False


class FakeSSM:
    def __init__(self, value=LOKI_TOKEN, error=None):
        self.value, self.error, self.calls = value, error, []

    def get_parameter(self, **request):
        self.calls.append(request)
        if self.error:
            raise self.error
        return {"Parameter": {"Name": request["Name"], "Type": "SecureString", "Value": self.value}}


class ParameterNotFound(Exception):
    pass


def loki_opener(body=LOKI_BODY, error=None, calls=None):
    def opener(request, timeout):
        if calls is not None:
            calls.append((request, timeout))
        assert request.get_method() == "GET", "Loki access must stay read-only"
        if error:
            raise error
        return FakeResponse(body)

    return opener


class AppLogsTest(unittest.TestCase):
    def test_success_reads_a_bounded_window_and_keeps_only_selected_fields(self):
        ssm, calls = FakeSSM(), []
        found = evidence.collect(ALARM_TIME, CONFIG, cloudwatch=None, loki_opener=loki_opener(calls=calls), ssm=ssm)

        self.assertEqual(ssm.calls, [{"Name": PARAMETER, "WithDecryption": True}])
        [(request, timeout)] = calls
        url = urllib.parse.urlsplit(request.full_url)
        self.assertEqual((url.scheme, url.netloc, url.path), ("https", "logs-prod-004.grafana.net", "/loki/api/v1/query_range"))
        params = dict(urllib.parse.parse_qsl(url.query))
        self.assertIn('namespace="collab-prod"', params["query"])
        self.assertIn('level="ERROR"', params["query"])
        self.assertLessEqual(int(params["limit"]), evidence.LOG_LIMIT)
        start, end = int(params["start"]), int(params["end"])
        self.assertLessEqual(end - start, 20 * 60 * 10**9, "query window must stay around the alarm")
        self.assertLessEqual(start, int(ALARM_TIME.timestamp()) * 10**9 - 15 * 60 * 10**9)
        self.assertLessEqual(timeout, 5, "HTTP timeout must stay well under the Lambda timeout")
        expected_auth = "Basic " + base64.b64encode(f"123456:{LOKI_TOKEN}".encode()).decode()
        self.assertEqual(request.get_header("Authorization"), expected_auth)

        self.assertEqual(found.logs_note, "")
        self.assertEqual(found.logs["error_records"], 5)
        self.assertEqual(found.logs["by_route_status"], {"POST /api/documents 500": 2, "GET /api/documents/{id} 503": 1, "other": 2})
        self.assertEqual(found.logs["trace_ids"], [TRACE_A, TRACE_B])

        text = diagnose.format_packet(diagnose.findings("collab-editor-prod-5xx-rate", ALARM_TIME, found), found, None)
        self.assertIn("App error logs (15 min): 5 error records; POST /api/documents 500 ×2", text)
        self.assertIn(TRACE_A, text)
        shared = text + json.dumps(found.to_dict())
        for raw in ("hunter2", "duplicate key", "cookie=session", "DROP TABLE", "user_id", "request_id", LOKI_TOKEN, "grafana.net"):
            self.assertNotIn(raw, shared)

    def test_results_are_bounded(self):
        many = {"status": "success", "data": {"resultType": "streams", "result": [
            {"stream": {}, "values": [[str(i), line(level="ERROR", route=f"GET /r{i}", status=500, trace_id=f"{i:032x}")]
                                      for i in range(evidence.LOG_LIMIT + 50)]}]}}
        found = evidence.collect(ALARM_TIME, CONFIG, loki_opener=loki_opener(many), ssm=FakeSSM())
        self.assertEqual(found.logs["error_records"], evidence.LOG_LIMIT)
        self.assertTrue(found.logs["truncated"])
        self.assertLessEqual(len(found.logs["by_route_status"]), 6)
        self.assertLessEqual(len(found.logs["trace_ids"]), 3)

    def test_http_error_leaves_a_short_note_and_the_rest_of_the_evidence(self):
        error = urllib.error.HTTPError(CONFIG["loki_url"], 401, "Unauthorized", {}, io.BytesIO(b"{}"))
        found = evidence.collect(ALARM_TIME, CONFIG, loki_opener=loki_opener(error=error), ssm=FakeSSM())
        self.assertIsNone(found.logs)
        self.assertEqual(found.logs_note, "Loki HTTP 401")
        text = diagnose.format_packet(diagnose.findings("x", ALARM_TIME, found), found, None)
        self.assertIn("Logs unavailable: Loki HTTP 401", text)
        self.assertNotIn(LOKI_TOKEN, text)

    def test_timeout_leaves_a_short_note(self):
        found = evidence.collect(ALARM_TIME, CONFIG, loki_opener=loki_opener(error=TimeoutError("timed out")), ssm=FakeSSM())
        self.assertIsNone(found.logs)
        self.assertEqual(found.logs_note, "timeout")

    def test_unset_config_queries_nothing(self):
        ssm, calls = FakeSSM(), []
        found = evidence.collect(ALARM_TIME, {}, cloudwatch=FakeCloudWatchStub(), loki_opener=loki_opener(calls=calls), ssm=ssm)
        self.assertEqual((ssm.calls, calls), ([], []))
        self.assertEqual(found.logs_note, "not configured")
        self.assertFalse([e for e in found.errors if e.startswith("logs")], "unset logs are a note, not an error")

    def test_missing_or_malformed_token_queries_nothing(self):
        for ssm, note in ((FakeSSM(error=ParameterNotFound("x")), "token unavailable (ParameterNotFound)"),
                          (FakeSSM(value=""), "token missing"),
                          (FakeSSM(value="glc_abc\r\nX-Injected: 1"), "token malformed")):
            calls = []
            found = evidence.collect(ALARM_TIME, CONFIG, loki_opener=loki_opener(calls=calls), ssm=ssm)
            self.assertEqual((found.logs, found.logs_note, calls), (None, note, []))

    def test_a_pasted_push_url_queries_the_same_base(self):
        calls = []
        evidence.collect(ALARM_TIME, dict(CONFIG, loki_url=CONFIG["loki_url"] + "/loki/api/v1/push"),
                         loki_opener=loki_opener(calls=calls), ssm=FakeSSM())
        self.assertTrue(calls[0][0].full_url.startswith("https://logs-prod-004.grafana.net/loki/api/v1/query_range?"))

    def test_non_https_url_is_refused(self):
        calls = []
        found = evidence.collect(ALARM_TIME, dict(CONFIG, loki_url="http://logs.example"), loki_opener=loki_opener(calls=calls), ssm=FakeSSM())
        self.assertEqual((found.logs_note, calls), ("not configured", []))


    def test_a_custom_github_opener_never_carries_the_loki_request(self):
        github_calls, loki_calls = [], []

        def github(request, timeout):
            github_calls.append(request.full_url)
            raise urllib.error.URLError("offline")

        evidence.collect(ALARM_TIME, dict(CONFIG, github_repo="o/r"), opener=github,
                         loki_opener=loki_opener(calls=loki_calls), ssm=FakeSSM())
        self.assertEqual(len(loki_calls), 1)
        self.assertTrue(github_calls)
        self.assertFalse([url for url in github_calls if "/loki/" in url])

class HandlerWithoutLogsTest(unittest.TestCase):
    def test_paging_still_goes_out_with_a_logs_unavailable_note(self):
        for key in ("LOKI_URL", "LOKI_USER", "LOKI_TOKEN_PARAMETER"):
            os.environ.pop(key, None)
        os.environ.update(SECRET_ID="s", ALB_DIMENSION="a", TARGET_GROUP_DIMENSION="t", GITHUB_REPO="")
        event = {"Records": [{"Sns": {"Message": (FIXTURES / "alarm.json").read_text()}}]}
        sent = []

        def sender(token, chat_id, text, reply_to=None):
            sent.append(text)
            return len(sent)

        def packet(alarm, secret):
            return handler_module.diagnostic_packet(
                alarm, secret, collect=lambda t, c: evidence.collect(t, c, cloudwatch=FakeCloudWatchStub(), ssm=FakeSSM()),
                summarize=lambda *args: None)

        secret = {"telegram_bot_token": "123456:abcdefghijklmnopqrstuvwxyz", "telegram_chat_id": "-100"}
        handler_module.handler(event, secret_loader=lambda _: secret, sender=sender, packet=packet)
        self.assertEqual(len(sent), 2)
        self.assertIn("Logs unavailable: not configured", sent[1])

    def test_handler_passes_loki_config_from_the_environment(self):
        os.environ.update(LOKI_URL=CONFIG["loki_url"], LOKI_USER="123456", LOKI_TOKEN_PARAMETER=PARAMETER)
        [alarm] = alarms_from_event({"Records": [{"Sns": {"Message": (FIXTURES / "alarm.json").read_text()}}]})
        seen = {}

        def collect(alarm_time, config):
            seen.update(config)
            return evidence.Evidence()

        handler_module.diagnostic_packet(alarm, {}, collect=collect, summarize=lambda *args: None)
        for key in ("LOKI_URL", "LOKI_USER", "LOKI_TOKEN_PARAMETER"):
            os.environ.pop(key, None)
        self.assertEqual({k: seen.get(k) for k in CONFIG}, CONFIG)


class FakeCloudWatchStub:
    def get_metric_data(self, **request):
        return {"MetricDataResults": []}


if __name__ == "__main__":
    unittest.main()

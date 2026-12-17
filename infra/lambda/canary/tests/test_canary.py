"""Unit tests of the canary Lambda (#369). No network except a local HTTP server, no AWS."""

import http.server
import logging
import os
import sys
import threading
import time
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))

import canary  # noqa: E402

ENV = {"PROBE_URL": "https://example.test/healthz", "METRIC_NAMESPACE": "Test/Canary", "ENVIRONMENT": "prod"}


class FakeCloudWatch:
    def __init__(self, fail_calls=()):
        self.calls, self.fail_calls, self.count = [], set(fail_calls), 0

    def put_metric_data(self, **kwargs):
        self.count += 1
        if self.count in self.fail_calls:
            raise ConnectionError("secret detail")
        self.calls.append(kwargs)


class FakeTime:
    """A clock that only moves when something sleeps or a probe takes time."""

    def __init__(self):
        self.now = 100.0

    def clock(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


class ProbeTest(unittest.TestCase):
    def serve(self, status, headers=(), body=b'{"status":"ok"}\n', drip=0.0):
        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):  # noqa: N802
                self.send_response(status if self.path == "/healthz" else 200)
                for name, value in headers:
                    self.send_header(name, value)
                body_out = b"" if status in (204, 302) else body
                self.send_header("Content-Length", str(len(body_out)))
                self.end_headers()
                try:
                    if not drip:
                        self.wfile.write(body_out)
                        return
                    for byte in body_out:
                        self.wfile.write(bytes([byte]))
                        self.wfile.flush()
                        if stop.wait(drip):
                            return
                except OSError:
                    pass

            def log_message(self, *args):
                pass

        stop = threading.Event()
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.01})
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        self.addCleanup(stop.set)
        return f"http://127.0.0.1:{server.server_port}/healthz"

    def test_only_200_is_healthy(self):
        for status, want in ((200, None), (204, "HTTP 204"), (404, "HTTP 404"), (502, "HTTP 502"), (503, "HTTP 503")):
            with self.subTest(status=status):
                self.assertEqual(canary.probe(self.serve(status)), want)

    def test_a_redirect_is_a_failure_even_when_its_target_answers_200(self):
        self.assertEqual(canary.probe(self.serve(302, [("Location", "/other")])), "HTTP 302")

    def test_200_from_something_else_is_a_failure(self):
        for body in (b"", b"<html>Welcome to nginx!</html>", b'{"status":"down"}', b'"ok"', b"[]"):
            with self.subTest(body=body):
                self.assertEqual(canary.probe(self.serve(200, body=body)), "unexpected body")

    def test_a_response_that_drips_in_is_cut_at_the_deadline(self):
        # Each byte arrives well within the socket timeout, the whole body would take over 3 s.
        url = self.serve(200, drip=0.2)
        started = time.monotonic()
        self.assertEqual(canary.within_deadline(canary.probe, url, deadline=0.3), "no answer in time")
        self.assertLess(time.monotonic() - started, 2)

    def test_within_the_deadline_the_result_is_kept(self):
        self.assertIsNone(canary.within_deadline(canary.probe, self.serve(200)))
        self.assertEqual(canary.within_deadline(canary.probe, self.serve(503)), "HTTP 503")

    def test_an_invocation_of_slow_probes_ends_before_the_lambda_timeout(self):
        last_probe = (canary.PROBES - 1) * canary.INTERVAL_SECONDS
        self.assertLess(last_probe + canary.PROBE_DEADLINE + 4, 60)  # 4 s: connect and read of one publish
        self.assertLess(canary.PROBE_DEADLINE + 4, canary.INTERVAL_SECONDS)

    def test_unreachable_and_timeout_are_failures(self):
        for error in (ConnectionRefusedError("x"), TimeoutError("x")):
            with self.subTest(error=type(error).__name__):
                def opener(request, timeout, error=error):
                    self.assertEqual(timeout, canary.PROBE_TIMEOUT)
                    raise error

                self.assertEqual(canary.probe("https://example.test", opener=opener), type(error).__name__)


class HandlerTest(unittest.TestCase):
    def setUp(self):
        patch = mock.patch.dict(os.environ, ENV)
        patch.start()
        self.addCleanup(patch.stop)
        self.time = FakeTime()

    def run_handler(self, client, check):
        return canary.handler({}, client=client, check=check, limit=lambda f, url: f(url), clock=self.time.clock, sleep=self.time.sleep)

    def test_four_probes_15_seconds_apart_whatever_a_probe_takes(self):
        starts = []

        def check(url):
            self.assertEqual(url, ENV["PROBE_URL"])
            starts.append(self.time.now - 100.0)
            self.time.now += canary.PROBE_TIMEOUT  # every probe times out
            return "TimeoutError"

        with self.assertLogs(level=logging.WARNING):
            self.run_handler(FakeCloudWatch(), check)
        self.assertEqual(starts, [0.0, 15.0, 30.0, 45.0])

    def test_each_result_is_published_at_once_in_high_resolution(self):
        client = FakeCloudWatch()
        published_before = []
        reasons = iter([None, "HTTP 503", "HTTP 503", None])

        def check(url):
            published_before.append(len(client.calls))
            return next(reasons)

        with self.assertLogs(level=logging.WARNING):
            result = self.run_handler(client, check)
        self.assertEqual(result, {"probes": 4, "failed": 2, "unpublished": 0})
        self.assertEqual(published_before, [0, 1, 2, 3])
        self.assertEqual([c["MetricData"][0]["Value"] for c in client.calls], [1.0, 0.0, 0.0, 1.0])
        for call in client.calls:
            self.assertEqual(call["Namespace"], "Test/Canary")
            datum = call["MetricData"][0]
            self.assertEqual(datum["MetricName"], "ProbeSuccess")
            self.assertEqual(datum["StorageResolution"], 1)
            self.assertEqual(datum["Dimensions"], [{"Name": "Environment", "Value": "prod"}])
            self.assertLess(abs((datetime.now(timezone.utc) - datum["Timestamp"]).total_seconds()), 10)

    def test_the_handler_runs_every_probe_under_the_deadline(self):
        client, limited = FakeCloudWatch(), []

        def limit(check, url):
            limited.append(url)
            return "no answer in time"

        with self.assertLogs(level=logging.WARNING):
            canary.handler({}, client=client, check=self.fail, limit=limit, clock=self.time.clock, sleep=self.time.sleep)
        self.assertEqual(limited, [ENV["PROBE_URL"]] * 4)
        self.assertEqual([c["MetricData"][0]["Value"] for c in client.calls], [0.0] * 4)

    def test_a_failed_publish_does_not_stop_the_next_probe(self):
        client = FakeCloudWatch(fail_calls={2})
        with self.assertLogs(level=logging.ERROR) as logs:
            result = self.run_handler(client, lambda url: None)
        self.assertEqual(result, {"probes": 4, "failed": 0, "unpublished": 1})
        self.assertEqual(len(client.calls), 3)
        self.assertIn("ConnectionError", logs.output[0])
        self.assertNotIn("secret detail", logs.output[0])


if __name__ == "__main__":
    unittest.main()

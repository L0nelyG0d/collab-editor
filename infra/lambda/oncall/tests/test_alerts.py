import http.client
import io
import json
import os
import sys
import unittest
import urllib.error
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))

import alarm as alarm_module  # noqa: E402
import handler as handler_module  # noqa: E402
import telegram  # noqa: E402

FIXTURES = Path(__file__).resolve().parent / "fixtures"
TOKEN = "123456:AAH-SECRET_TOKEN_VALUE_abcdefghij"


def sns_event(*messages):
    return {"Records": [{"EventSource": "aws:sns", "Sns": {"Message": m}} for m in messages]}


def fixture(name):
    return (FIXTURES / name).read_text()


class FakeResponse:
    def __init__(self, body):
        self._body = json.dumps(body).encode()

    def read(self):
        return self._body

    def __enter__(self):
        return self

    def __exit__(self, *args):
        return False


def http_error(status, body):
    return urllib.error.HTTPError(
        f"https://api.telegram.org/bot{TOKEN}/sendMessage", status, "error", {}, io.BytesIO(json.dumps(body).encode())
    )


class ParseAndFormatTest(unittest.TestCase):
    def test_alarm_message_is_parsed_with_region_from_arn(self):
        [alarm] = alarm_module.alarms_from_event(sns_event(fixture("alarm.json")))
        self.assertEqual(alarm.name, "collab-editor-prod-5xx-rate")
        self.assertEqual(alarm.state, "ALARM")
        self.assertEqual(alarm.old_state, "OK")
        self.assertEqual(alarm.region, "ap-southeast-2")
        self.assertIn("ap-southeast-2.console.aws.amazon.com", alarm.console_url)
        self.assertIn("collab-editor-prod-5xx-rate", alarm.console_url)

    def test_alarm_text_has_headline_reason_time_and_link(self):
        [alarm] = alarm_module.alarms_from_event(sns_event(fixture("alarm.json")))
        text = alarm_module.format_alarm(alarm, "prod")
        first = text.splitlines()[0]
        self.assertIn("PROD ALERT", first)
        self.assertIn("collab-editor-prod-5xx-rate", first)
        self.assertIn("OK → ALARM", text)
        self.assertIn("Threshold Crossed", text)
        self.assertIn("2026-12-10T20:15:00", text)
        self.assertIn("https://ap-southeast-2.console.aws.amazon.com", text)

    def test_ok_message_reports_recovery(self):
        [alarm] = alarm_module.alarms_from_event(sns_event(fixture("ok.json")))
        self.assertIn("PROD RECOVERED", alarm_module.format_alarm(alarm, "prod").splitlines()[0])

    def test_first_data_ok_is_not_called_a_recovery(self):
        body = json.loads(fixture("ok.json"))
        body["OldStateValue"] = "INSUFFICIENT_DATA"
        [alarm] = alarm_module.alarms_from_event(sns_event(json.dumps(body)))
        first = alarm_module.format_alarm(alarm, "prod").splitlines()[0]
        self.assertIn("MONITORING OK", first)
        self.assertNotIn("RECOVERED", first)

    def test_non_alarm_records_are_skipped(self):
        event = sns_event("not json", json.dumps({"hello": "world"}), fixture("alarm.json"))
        event["Records"].append({"Sns": {}})
        self.assertEqual(len(alarm_module.alarms_from_event(event)), 1)
        self.assertEqual(alarm_module.alarms_from_event({}), [])

    def test_long_text_is_cut_to_the_telegram_limit(self):
        self.assertEqual(len(alarm_module.truncate("x" * 5000)), alarm_module.TELEGRAM_LIMIT)
        self.assertEqual(alarm_module.truncate("short"), "short")


class SendMessageTest(unittest.TestCase):
    def setUp(self):
        self.sleeps = []

    def test_success_posts_json_to_the_bot_endpoint(self):
        seen = {}

        def opener(request, timeout):
            seen["url"] = request.full_url
            seen["body"] = json.loads(request.data)
            seen["timeout"] = timeout
            return FakeResponse({"ok": True})

        telegram.send_message(TOKEN, "-100123", "hello", opener=opener, sleep=self.sleeps.append)
        self.assertTrue(seen["url"].endswith("/sendMessage"))
        self.assertEqual(seen["body"]["chat_id"], "-100123")
        self.assertEqual(seen["body"]["text"], "hello")
        self.assertNotIn("parse_mode", seen["body"])
        self.assertEqual(seen["body"]["link_preview_options"], {"is_disabled": True})
        self.assertEqual(seen["timeout"], 5.0)
        self.assertEqual(self.sleeps, [])

    def test_server_errors_are_retried_with_backoff(self):
        calls = []

        def opener(request, timeout):
            calls.append(1)
            if len(calls) < 3:
                raise http_error(502, {"ok": False, "description": "Bad Gateway"})
            return FakeResponse({"ok": True})

        telegram.send_message(TOKEN, "1", "hi", opener=opener, sleep=self.sleeps.append)
        self.assertEqual(len(calls), 3)
        self.assertEqual(len(self.sleeps), 2)
        self.assertTrue(1 <= self.sleeps[0] < 1.5 and 2 <= self.sleeps[1] < 2.5)

    def test_rate_limit_waits_for_retry_after(self):
        calls = []

        def opener(request, timeout):
            calls.append(1)
            if len(calls) == 1:
                raise http_error(429, {"ok": False, "description": "Too Many Requests", "parameters": {"retry_after": 3}})
            return FakeResponse({"ok": True})

        telegram.send_message(TOKEN, "1", "hi", opener=opener, sleep=self.sleeps.append)
        self.assertEqual(self.sleeps, [3.0])

    def test_client_errors_fail_fast_without_the_token(self):
        def opener(request, timeout):
            raise http_error(400, {"ok": False, "description": "Bad Request: chat not found"})

        with self.assertRaises(telegram.TelegramError) as caught:
            telegram.send_message(TOKEN, "1", "hi", opener=opener, sleep=self.sleeps.append)
        self.assertIn("chat not found", str(caught.exception))
        self.assertNotIn(TOKEN, str(caught.exception))
        self.assertEqual(self.sleeps, [])

    def test_unexpected_errors_never_leak_the_token(self):
        def invalid_url(request, timeout):
            raise http.client.InvalidURL(f"URL can't contain control characters. '/bot{TOKEN} /sendMessage'")

        with self.assertRaises(telegram.TelegramError) as caught:
            telegram.send_message(TOKEN, "1", "hi", opener=invalid_url, sleep=self.sleeps.append)
        self.assertNotIn(TOKEN, str(caught.exception))
        self.assertIn("InvalidURL", str(caught.exception))
        self.assertEqual(self.sleeps, [])

        def broken_body(request, timeout):
            raise http.client.IncompleteRead(b"")

        with self.assertRaises(telegram.TelegramError):
            telegram.send_message(TOKEN, "1", "hi", opener=broken_body, sleep=self.sleeps.append)
        self.assertEqual(len(self.sleeps), 2)

    def test_network_errors_never_leak_the_token(self):
        def opener(request, timeout):
            raise urllib.error.URLError(f"cannot reach https://api.telegram.org/bot{TOKEN}/sendMessage")

        with self.assertRaises(telegram.TelegramError) as caught:
            telegram.send_message(TOKEN, "1", "hi", opener=opener, sleep=self.sleeps.append)
        self.assertNotIn(TOKEN, str(caught.exception))
        self.assertEqual(len(self.sleeps), 2)


class FakeSecretsClient:
    def __init__(self, value):
        self.value = value
        self.calls = 0

    def get_secret_value(self, SecretId):
        self.calls += 1
        if isinstance(self.value, Exception):
            raise self.value
        return {"SecretString": self.value}


class HandlerTest(unittest.TestCase):
    def setUp(self):
        handler_module._secret_cache.update(value=None, loaded_at=0.0)
        os.environ["SECRET_ID"] = "collab-editor-prod/oncall"
        os.environ["ENVIRONMENT"] = "prod"
        self.sent = []

    def secret(self, _secret_id):
        return {"telegram_bot_token": TOKEN, "telegram_chat_id": -100123}

    def sender(self, token, chat_id, text, reply_to=None):
        self.sent.append((token, chat_id, text, reply_to))
        return len(self.sent)

    def test_each_alarm_is_sent(self):
        os.environ["DIAGNOSIS"] = "off"
        try:
            result = handler_module.handler(
                sns_event(fixture("alarm.json"), fixture("ok.json")), secret_loader=self.secret, sender=self.sender
            )
        finally:
            del os.environ["DIAGNOSIS"]
        self.assertEqual(result, {"sent": 2})
        self.assertEqual([sent[1] for sent in self.sent], ["-100123", "-100123"])
        self.assertIn("ALERT", self.sent[0][2])
        self.assertIn("RECOVERED", self.sent[1][2])

    def test_event_without_alarms_does_not_read_the_secret(self):
        def fail(_):
            raise AssertionError("secret read")

        self.assertEqual(handler_module.handler({"Records": []}, secret_loader=fail, sender=self.sender), {"sent": 0})

    def test_failed_send_fails_the_invocation_so_lambda_retries(self):
        def broken(token, chat_id, text, reply_to=None):
            raise telegram.TelegramError("Telegram HTTP 400: chat not found")

        with self.assertLogs(level="ERROR") as logs, self.assertRaises(telegram.TelegramError):
            handler_module.handler(sns_event(fixture("alarm.json")), secret_loader=self.secret, sender=broken)
        self.assertNotIn(TOKEN, "\n".join(logs.output))

    def test_secret_is_validated_and_cached(self):
        client = FakeSecretsClient(json.dumps({"telegram_bot_token": f" {TOKEN}\n", "telegram_chat_id": -1}))
        clock = iter([0.0, 0.0, 10.0])
        load = lambda: handler_module.load_secret("id", client=client, now=lambda: next(clock))  # noqa: E731
        self.assertEqual(load()["telegram_chat_id"], "-1")
        self.assertEqual(load()["telegram_bot_token"], TOKEN)
        self.assertEqual(client.calls, 1)

    def test_secret_without_value_or_fields_is_a_config_error(self):
        bad = [
            RuntimeError("ResourceNotFound"),
            "not json",
            json.dumps(["list"]),
            json.dumps({"telegram_bot_token": TOKEN}),
            json.dumps({"telegram_bot_token": TOKEN.replace(":", ": "), "telegram_chat_id": "-1"}),
            json.dumps({"telegram_bot_token": "not-a-token", "telegram_chat_id": "-1"}),
            json.dumps({"telegram_bot_token": TOKEN, "telegram_chat_id": "my group"}),
        ]
        for value in bad:
            handler_module._secret_cache.update(value=None, loaded_at=0.0)
            with self.assertRaises(handler_module.ConfigError) as caught:
                handler_module.load_secret("id", client=FakeSecretsClient(value))
            self.assertNotIn(TOKEN, str(caught.exception))


if __name__ == "__main__":
    unittest.main()

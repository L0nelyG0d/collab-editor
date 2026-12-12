"""Lambda entry point: CloudWatch alarm (via SNS) → Telegram message.

All alarms are paged first. For ALARM states, the AI On-Call Responder then replies to each
successful page with a read-only diagnostic packet.

Configuration (environment variables, set by infra/environments/prod/alerts.tf):
  SECRET_ID       Secrets Manager secret with JSON {"telegram_bot_token", "telegram_chat_id",
                  optional "gemini_api_key"}
  ENVIRONMENT     label shown in the message, e.g. "prod"
  ALB_DIMENSION, TARGET_GROUP_DIMENSION  CloudWatch dimensions of the production ALB
  GITHUB_REPO     owner/name of the public repository, for production deploys, their diff and commits
  LOKI_URL, LOKI_USER  Grafana Cloud Loki URL and numeric user (instance ID) for app log evidence
  LOKI_TOKEN_PARAMETER SSM SecureString parameter holding a read-only (logs:read) Grafana token
  GEMINI_MODEL    Gemini model for the AI summary (default gemini-flash-latest)
  DIAGNOSIS       "off" disables the diagnostic reply
"""

import json
import logging
import os
import re
import time

import awsclient
import diagnose
import evidence as evidence_module
import gemini
from alarm import Alarm, alarms_from_event, format_alarm, truncate
from telegram import TelegramError, send_message

logger = logging.getLogger()
logger.setLevel(logging.INFO)

_SECRET_TTL_SECONDS = 300
_TOKEN_FORMAT = re.compile(r"^[0-9]+:[A-Za-z0-9_-]{20,}$")
_CHAT_FORMAT = re.compile(r"^-?[0-9]+$|^@[A-Za-z0-9_]{5,}$")
# Seconds the diagnosis needs at worst (evidence + Gemini) and the reply send needs at worst.
_DIAGNOSIS_BUDGET = 63  # ≤ 8 GitHub calls × 3 s + CloudWatch 2 × 8 s + SSM 4 s + Loki 4 s + Gemini 8 s
_REPLY_BUDGET = 22
_secret_cache: dict = {"value": None, "loaded_at": 0.0}


class ConfigError(Exception):
    """The secret is missing, has no value yet, or lacks a required field."""


def load_secret(secret_id: str, *, client=None, now=time.monotonic) -> dict:
    """Read and cache the secret; the value never leaves this function in a log line."""
    cached = _secret_cache["value"]
    if cached is not None and now() - _secret_cache["loaded_at"] < _SECRET_TTL_SECONDS:
        return cached
    if client is None:
        client = awsclient.client("secretsmanager")
    try:
        raw = client.get_secret_value(SecretId=secret_id)["SecretString"]
    except Exception as error:  # noqa: BLE001 - report the AWS error type only
        raise ConfigError(f"cannot read secret {secret_id}: {type(error).__name__}") from None
    try:
        value = json.loads(raw)
    except ValueError:
        raise ConfigError(f"secret {secret_id} is not JSON") from None
    if not isinstance(value, dict):
        raise ConfigError(f"secret {secret_id} is not a JSON object")
    for field in ("telegram_bot_token", "telegram_chat_id"):
        if not value.get(field):
            raise ConfigError(f"secret {secret_id} has no {field}")
        value[field] = str(value[field]).strip()
    # Checked here so a pasted space or newline fails with a clear message and the token never
    # reaches a URL error that would quote it.
    if not _TOKEN_FORMAT.match(value["telegram_bot_token"]):
        raise ConfigError(f"secret {secret_id}: telegram_bot_token does not look like a bot token")
    if not _CHAT_FORMAT.match(value["telegram_chat_id"]):
        raise ConfigError(f"secret {secret_id}: telegram_chat_id must be a number such as -100123")
    _secret_cache.update(value=value, loaded_at=now())
    return value


def diagnostic_packet(alarm: Alarm, secret: dict, *, collect=evidence_module.collect, summarize=gemini.summarize) -> str:
    """Read-only diagnosis for one alarm. Never raises: a failure becomes a short note."""
    try:
        alarm_time = evidence_module.parse_time_or_none(alarm.time)
        time_note = None
        if alarm_time is None:  # #107: no StateChangeTime, so the window is anchored to now
            alarm_time = evidence_module.parse_time("")
            time_note = (f"Alarm time missing: the metric window ends at processing time "
                         f"{alarm_time:%Y-%m-%d %H:%M} UTC, not when the alarm fired.")
        config = {
            "alb_dimension": os.environ.get("ALB_DIMENSION", ""),
            "target_group_dimension": os.environ.get("TARGET_GROUP_DIMENSION", ""),
            "github_repo": os.environ.get("GITHUB_REPO", ""),
            "loki_url": os.environ.get("LOKI_URL", ""),
            "loki_user": os.environ.get("LOKI_USER", ""),
            "loki_token_parameter": os.environ.get("LOKI_TOKEN_PARAMETER", ""),
        }
        found = collect(alarm_time, config)
        result = diagnose.findings(alarm.name, alarm_time, found)
        ai_summary = summarize(
            secret.get("gemini_api_key", ""),
            os.environ.get("GEMINI_MODEL", "gemini-flash-latest"),
            {"name": alarm.name, "description": alarm.description, "reason": alarm.reason, "time": alarm.time},
            {key: value for key, value in result.items() if key != "actions"},
            found.to_dict(),
        )
        text = diagnose.format_packet(result, found, ai_summary)
        if time_note:
            head, _, rest = text.partition("\n")
            text = f"{head}\n{time_note}\n{rest}"
        return text
    except Exception as error:  # noqa: BLE001 - the page must not depend on the diagnosis
        logger.error(json.dumps({"msg": "diagnosis failed", "alarm": alarm.name, "error": type(error).__name__}))
        return f"🩺 Diagnosis unavailable ({type(error).__name__}). Follow the Runbook in _docs/alerts.md."


def _remaining_seconds(context) -> float:
    try:
        return context.get_remaining_time_in_millis() / 1000
    except AttributeError:
        return float("inf")  # unit tests and local runs have no Lambda context


def handler(event, context=None, *, secret_loader=load_secret, sender=send_message, packet=diagnostic_packet):
    environment = os.environ.get("ENVIRONMENT", "prod")
    alarms = alarms_from_event(event)
    if not alarms:
        logger.info(json.dumps({"msg": "no alarm in event"}))
        return {"sent": 0}

    secret = secret_loader(os.environ["SECRET_ID"])
    token, chat_id = secret["telegram_bot_token"], str(secret["telegram_chat_id"])
    pages = []
    failures = []
    for alarm in alarms:
        text = format_alarm(alarm, environment)
        try:
            message_id = sender(token, chat_id, text)
            pages.append((alarm, message_id))
            logger.info(json.dumps({"msg": "alert sent", "alarm": alarm.name, "state": alarm.state}))
        except TelegramError as error:
            failures.append(alarm.name)
            logger.error(json.dumps({"msg": "alert not sent", "alarm": alarm.name, "error": str(error)}))

    for alarm, message_id in pages:
        if alarm.state != "ALARM" or os.environ.get("DIAGNOSIS", "on") == "off":
            continue
        # Once the page is out, nothing below may fail the invocation or run past the timeout:
        # either would make Lambda retry the event and page everyone a second time.
        try:
            if _remaining_seconds(context) < _DIAGNOSIS_BUDGET + _REPLY_BUDGET:
                logger.warning(json.dumps({"msg": "diagnosis skipped: not enough time left", "alarm": alarm.name}))
                continue
            text = packet(alarm, secret)
            if _remaining_seconds(context) < _REPLY_BUDGET:
                logger.warning(json.dumps({"msg": "diagnosis reply skipped: not enough time left", "alarm": alarm.name}))
                continue
            sender(token, chat_id, truncate(text), reply_to=message_id)
            logger.info(json.dumps({"msg": "diagnosis sent", "alarm": alarm.name}))
        except Exception as error:  # noqa: BLE001
            reason = str(error) if isinstance(error, TelegramError) else type(error).__name__
            logger.error(json.dumps({"msg": "diagnosis not sent", "alarm": alarm.name, "error": reason}))
    if failures:
        # Failing the invocation lets Lambda retry the asynchronous SNS delivery.
        raise TelegramError(f"{len(failures)} alert(s) not sent: {', '.join(failures)}")
    return {"sent": len(pages)}

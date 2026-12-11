"""Lambda entry point: CloudWatch alarm (via SNS) → Telegram message.

Configuration (environment variables, set by infra/environments/prod/alerts.tf):
  SECRET_ID    Secrets Manager secret with JSON {"telegram_bot_token": "...", "telegram_chat_id": "..."}
  ENVIRONMENT  label shown in the message, e.g. "prod"
"""

import json
import logging
import os
import re
import time

from alarm import alarms_from_event, format_alarm
from telegram import TelegramError, send_message

logger = logging.getLogger()
logger.setLevel(logging.INFO)

_SECRET_TTL_SECONDS = 300
_TOKEN_FORMAT = re.compile(r"^[0-9]+:[A-Za-z0-9_-]{20,}$")
_CHAT_FORMAT = re.compile(r"^-?[0-9]+$|^@[A-Za-z0-9_]{5,}$")
# Short timeouts and few retries: the page must go out well inside the Lambda timeout.
_AWS_CLIENT_CONFIG = {"connect_timeout": 3, "read_timeout": 5, "retries": {"max_attempts": 2, "mode": "standard"}}


def aws_client(service: str):
    import boto3  # Provided by the Lambda Python runtime; imported lazily for unit tests.
    from botocore.config import Config

    return boto3.client(service, config=Config(**_AWS_CLIENT_CONFIG))


_secret_cache: dict = {"value": None, "loaded_at": 0.0}


class ConfigError(Exception):
    """The secret is missing, has no value yet, or lacks a required field."""


def load_secret(secret_id: str, *, client=None, now=time.monotonic) -> dict:
    """Read and cache the secret; the value never leaves this function in a log line."""
    cached = _secret_cache["value"]
    if cached is not None and now() - _secret_cache["loaded_at"] < _SECRET_TTL_SECONDS:
        return cached
    if client is None:
        client = aws_client("secretsmanager")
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


def handler(event, context=None, *, secret_loader=load_secret, sender=send_message):
    environment = os.environ.get("ENVIRONMENT", "prod")
    alarms = alarms_from_event(event)
    if not alarms:
        logger.info(json.dumps({"msg": "no alarm in event"}))
        return {"sent": 0}

    secret = secret_loader(os.environ["SECRET_ID"])
    sent = 0
    failures = []
    for alarm in alarms:
        text = format_alarm(alarm, environment)
        try:
            sender(secret["telegram_bot_token"], str(secret["telegram_chat_id"]), text)
            sent += 1
            logger.info(json.dumps({"msg": "alert sent", "alarm": alarm.name, "state": alarm.state}))
        except TelegramError as error:
            failures.append(alarm.name)
            logger.error(json.dumps({"msg": "alert not sent", "alarm": alarm.name, "error": str(error)}))
    if failures:
        # Failing the invocation lets Lambda retry the asynchronous SNS delivery.
        raise TelegramError(f"{len(failures)} alert(s) not sent: {', '.join(failures)}")
    return {"sent": sent}

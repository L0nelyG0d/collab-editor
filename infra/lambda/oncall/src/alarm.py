"""Parse CloudWatch alarm notifications delivered through SNS and format them for Telegram."""

import json
from dataclasses import dataclass
from urllib.parse import quote

# Telegram rejects messages longer than 4096 characters.
TELEGRAM_LIMIT = 4096


@dataclass(frozen=True)
class Alarm:
    name: str
    description: str
    state: str
    old_state: str
    reason: str
    time: str
    region: str
    account: str

    @property
    def console_url(self) -> str:
        if not self.region:
            return ""
        return (
            f"https://{self.region}.console.aws.amazon.com/cloudwatch/home"
            f"?region={self.region}#alarmsV2:alarm/{quote(self.name, safe='')}"
        )


def alarms_from_event(event: dict) -> list[Alarm]:
    """Return every CloudWatch alarm carried by an SNS event; skip records that are not alarms."""
    alarms = []
    for record in event.get("Records") or []:
        message = (record.get("Sns") or {}).get("Message")
        if not message:
            continue
        try:
            body = json.loads(message)
        except (TypeError, ValueError):
            continue
        if not isinstance(body, dict) or "AlarmName" not in body:
            continue
        alarms.append(parse_alarm(body))
    return alarms


def parse_alarm(body: dict) -> Alarm:
    # The message's Region is a display name ("Asia Pacific (Sydney)"); the ARN has the code.
    arn_parts = str(body.get("AlarmArn", "")).split(":")
    region = arn_parts[3] if len(arn_parts) > 4 else ""
    account = arn_parts[4] if len(arn_parts) > 4 else str(body.get("AWSAccountId", ""))
    return Alarm(
        name=str(body.get("AlarmName", "")),
        description=str(body.get("AlarmDescription") or ""),
        state=str(body.get("NewStateValue", "")),
        old_state=str(body.get("OldStateValue", "")),
        reason=str(body.get("NewStateReason", "")),
        time=str(body.get("StateChangeTime", "")),
        region=region,
        account=account,
    )


def format_alarm(alarm: Alarm, environment: str) -> str:
    """Plain text (no parse_mode), so nothing in an alarm reason can break the message."""
    if alarm.state == "ALARM":
        headline = f"🔴 {environment.upper()} ALERT: {alarm.name}"
    elif alarm.state == "OK" and alarm.old_state == "ALARM":
        headline = f"✅ {environment.upper()} RECOVERED: {alarm.name}"
    elif alarm.state == "OK":
        # INSUFFICIENT_DATA → OK: a new alarm got its first data (for example after terraform apply).
        headline = f"ℹ️ {environment.upper()} MONITORING OK: {alarm.name}"
    else:
        headline = f"⚪ {environment.upper()} {alarm.state or 'UNKNOWN'}: {alarm.name}"

    lines = [headline]
    if alarm.description:
        lines.append(alarm.description)
    lines.append(f"State: {alarm.old_state or '?'} → {alarm.state or '?'}")
    if alarm.reason:
        lines.append(f"Reason: {alarm.reason}")
    if alarm.time:
        lines.append(f"Time (UTC): {alarm.time}")
    if alarm.region:
        lines.append(f"Region: {alarm.region}")
    if alarm.console_url:
        lines.append(f"Alarm: {alarm.console_url}")
    return truncate("\n".join(lines))


def truncate(text: str, limit: int = TELEGRAM_LIMIT) -> str:
    if len(text) <= limit:
        return text
    return text[: limit - 1] + "…"

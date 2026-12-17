"""Canary: probes the public /healthz every 15 seconds and publishes each result to CloudWatch (#369).

EventBridge starts one invocation a minute; it makes four probes, at 0, 15, 30 and 45 s. Every result
is published at once as a high-resolution metric (1 = HTTP 200 with the app's own body, 0 = anything else), so the alarm on it
does not wait for the ALB's one-minute metrics, which CloudWatch evaluates minutes late.

Configuration (environment variables, set by infra/environments/prod/canary.tf):
  PROBE_URL         URL to probe, e.g. https://collabeditor.com/healthz
  METRIC_NAMESPACE  CloudWatch namespace; the role may publish to this one only
  ENVIRONMENT       value of the metric's only dimension, e.g. "prod"
"""

import json
import logging
import os
import threading
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone

logger = logging.getLogger()
logger.setLevel(logging.INFO)

METRIC_NAME = "ProbeSuccess"
PROBES = 4
INTERVAL_SECONDS = 15
PROBE_TIMEOUT = 5.0  # per socket operation
# For the whole probe, DNS and a response that drips in byte by byte included. Without it one probe could
# outlive the invocation and publish nothing, and the alarm would keep its state during an outage.
# The last probe starts at 45 s: 45 + 7 + a publish of at most about 4 s stays under the 60 s Lambda timeout.
PROBE_DEADLINE = 7.0
MAX_BODY = 1024


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    """/healthz never redirects; a redirect means something else answers, so it counts as a failure."""

    def redirect_request(self, *args, **kwargs):
        return None


_opener = urllib.request.build_opener(_NoRedirect)


def _cloudwatch():
    import boto3  # Provided by the Lambda Python runtime; imported lazily for unit tests.
    from botocore.config import Config

    return boto3.client(
        "cloudwatch", config=Config(connect_timeout=2, read_timeout=2, retries={"total_max_attempts": 1})
    )


def probe(url: str, *, opener=_opener.open) -> str | None:
    """None when the URL answers 200 with the app's {"status": "ok"}, else a short reason."""
    request = urllib.request.Request(url, headers={"User-Agent": "collab-editor-canary"})
    try:
        with opener(request, timeout=PROBE_TIMEOUT) as response:
            if response.status != 200:
                return f"HTTP {response.status}"
            return None if _is_app_body(response.read(MAX_BODY)) else "unexpected body"
    except urllib.error.HTTPError as error:
        error.close()
        return f"HTTP {error.code}"
    except Exception as error:  # noqa: BLE001 - DNS, TLS, refused, timeout: the site is not reachable
        return type(error).__name__


def _is_app_body(body: bytes) -> bool:
    """Another server that answers 200 (a default page, a parked domain) is not the app."""
    try:
        return json.loads(body)["status"] == "ok"
    except (ValueError, KeyError, TypeError):
        return False


def within_deadline(check, url: str, *, deadline: float = PROBE_DEADLINE) -> str | None:
    """check(url), or a failure when it takes longer than the deadline. A thread, because a signal cannot
    interrupt a blocked DNS lookup; a late thread is left behind and its result ignored."""
    result = []
    thread = threading.Thread(target=lambda: result.append(check(url)), daemon=True)
    thread.start()
    thread.join(deadline)
    return result[0] if result else "no answer in time"


def publish(client, namespace: str, environment: str, ok: bool, at: datetime) -> None:
    client.put_metric_data(
        Namespace=namespace,
        MetricData=[{
            "MetricName": METRIC_NAME,
            "Dimensions": [{"Name": "Environment", "Value": environment}],
            "Timestamp": at,
            "Value": 1.0 if ok else 0.0,
            "Unit": "None",
            "StorageResolution": 1,
        }],
    )


def handler(event, context=None, *, client=None, check=probe, limit=within_deadline, clock=time.monotonic, sleep=time.sleep):
    url = os.environ["PROBE_URL"]
    namespace = os.environ["METRIC_NAMESPACE"]
    environment = os.environ["ENVIRONMENT"]
    if client is None:
        client = _cloudwatch()
    start = clock()
    failed = unpublished = 0
    for number in range(PROBES):
        sleep(max(0.0, start + number * INTERVAL_SECONDS - clock()))
        at = datetime.now(timezone.utc)
        reason = limit(check, url)
        if reason is not None:
            failed += 1
            logger.warning(json.dumps({"msg": "probe failed", "reason": reason}))
        try:
            publish(client, namespace, environment, reason is None, at)
        except Exception as error:  # noqa: BLE001 - the next probe still has to run
            unpublished += 1
            logger.error(json.dumps({"msg": "metric not published", "error": type(error).__name__}))
    return {"probes": PROBES, "failed": failed, "unpublished": unpublished}

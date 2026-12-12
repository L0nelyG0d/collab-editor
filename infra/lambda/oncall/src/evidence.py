"""Read-only evidence for an alarm: recent ALB metrics, production deploys and their diff, recent commits,
and counts of recent error-level app log records from Grafana Cloud Loki.

Every source is optional: a failure is recorded in `errors` and the rest still works,
so a broken source never stops the alert itself.
"""

import base64
import http.client
import json
import os
import re
import socket
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass, field
from datetime import datetime, timedelta, timezone

import awsclient

WINDOW_MINUTES = 15
GITHUB_TIMEOUT = 3.0
# App logs (#118): a bounded LogQL query over the structured JSON logs of the prod pods.
LOKI_TIMEOUT = 4.0  # total budget for the whole Loki call (#136), not per socket read
LOKI_MAX_BYTES = 2_000_000
LOG_LIMIT = 200
LOG_QUERY = '{namespace="collab-prod", container="app"} | json | level="ERROR"'
_TRACE_ID = re.compile(r"^[0-9a-f]{32}$")
_ROUTE = re.compile(r"^[A-Z]{3,7} /[A-Za-z0-9_./{}-]{0,80}$|^unmatched$")
_LOKI_USER = re.compile(r"^[0-9]{1,12}$")
_LOKI_TOKEN = re.compile(r"^[A-Za-z0-9_=+/.-]{20,512}$")

# (id, metric name, statistic, dimension set)
METRICS = [
    ("requests", "RequestCount", "Sum", "alb"),
    ("target5xx", "HTTPCode_Target_5XX_Count", "Sum", "alb"),
    ("elb5xx", "HTTPCode_ELB_5XX_Count", "Sum", "alb"),
    ("p95", "TargetResponseTime", "p95", "alb"),
    ("healthy", "HealthyHostCount", "Minimum", "tg"),
    ("unhealthy", "UnHealthyHostCount", "Maximum", "tg"),
]


@dataclass
class Evidence:
    metrics: dict = field(default_factory=dict)  # id -> values, oldest first, one per minute
    commits: list = field(default_factory=list)  # newest first: {sha, message, author, date}
    deploys: list = field(default_factory=list)  # production deploys, newest first: {sha, state, started_at, url}
    diff_label: str = ""  # what changed_files describes
    changed_files: list = field(default_factory=list)  # "path (+a -d)"
    errors: list = field(default_factory=list)
    logs: dict | None = None  # app_logs() summary; never raw log lines
    logs_note: str = ""  # why logs are unavailable, e.g. "not configured", "timeout"

    def to_dict(self) -> dict:
        return {
            "metrics_last_15_min": self.metrics,
            "recent_commits": [{k: v for k, v in c.items() if k != "full_sha"} for c in self.commits],
            "recent_production_deploys": [{k: v for k, v in d.items() if k != "full_sha"} for d in self.deploys],
            "changed_files": {"what": self.diff_label, "files": self.changed_files},
            "app_error_logs_last_15_min": self.logs or {"unavailable": self.logs_note},
            "unavailable": self.errors,
        }


def collect(alarm_time: datetime, config: dict, *, cloudwatch=None, opener=urllib.request.urlopen, ssm=None) -> Evidence:
    evidence = Evidence()
    try:
        evidence.metrics = alb_metrics(alarm_time, config, cloudwatch)
    except Exception as error:  # noqa: BLE001 - evidence is best effort
        evidence.errors.append(f"metrics: {type(error).__name__}")
    try:
        evidence.logs = app_logs(alarm_time, config, ssm, opener)
    except LogsUnavailable as error:
        evidence.logs_note = str(error)
    except Exception as error:  # noqa: BLE001
        evidence.logs_note = _describe_logs(error)

    repo = config.get("github_repo")
    if not repo:
        return evidence
    try:
        evidence.deploys = production_deploys(repo, opener)
    except Exception as error:  # noqa: BLE001
        evidence.errors.append(f"deploys: {_describe(error)}")
    try:
        evidence.commits = recent_commits(repo, opener)
    except Exception as error:  # noqa: BLE001
        evidence.errors.append(f"commits: {_describe(error)}")
    try:
        evidence.diff_label, evidence.changed_files = deploy_diff(repo, alarm_time, evidence, opener)
    except Exception as error:  # noqa: BLE001
        evidence.errors.append(f"diff: {_describe(error)}")
    return evidence


def alb_metrics(alarm_time: datetime, config: dict, cloudwatch) -> dict:
    if cloudwatch is None:
        cloudwatch = awsclient.client("cloudwatch")
    dimensions = {
        "alb": [{"Name": "LoadBalancer", "Value": config["alb_dimension"]}],
        "tg": [
            {"Name": "LoadBalancer", "Value": config["alb_dimension"]},
            {"Name": "TargetGroup", "Value": config["target_group_dimension"]},
        ],
    }
    queries = [
        {
            "Id": metric_id,
            "MetricStat": {
                "Metric": {"Namespace": "AWS/ApplicationELB", "MetricName": name, "Dimensions": dimensions[dims]},
                "Period": 60,
                "Stat": stat,
            },
            "ReturnData": True,
        }
        for metric_id, name, stat, dims in METRICS
    ]
    window_end = alarm_time.replace(second=0, microsecond=0)
    response = cloudwatch.get_metric_data(
        MetricDataQueries=queries,
        StartTime=window_end - timedelta(minutes=WINDOW_MINUTES),
        EndTime=window_end,
        ScanBy="TimestampAscending",
    )
    return {
        result["Id"]: [round(value, 3) for value in result.get("Values", [])]
        for result in response.get("MetricDataResults", [])
    }


class LogsUnavailable(Exception):
    """App logs are not configured or the token cannot be used; the message is safe to show."""


def app_logs(alarm_time: datetime, config: dict, ssm, opener) -> dict:
    """Counts of error-level app log records around the alarm, by route and status, plus a few trace IDs.

    Only these selected fields leave this function: raw log lines may hold error texts and are
    never passed on to Telegram or Gemini."""
    url, user, parameter = (config.get(k) or "" for k in ("loki_url", "loki_user", "loki_token_parameter"))
    if not (url.startswith("https://") and _LOKI_USER.match(user) and parameter):
        raise LogsUnavailable("not configured")
    if ssm is None:
        ssm = awsclient.client("ssm", fast=True)
    try:
        token = ssm.get_parameter(Name=parameter, WithDecryption=True)["Parameter"]["Value"].strip()
    except Exception as error:  # noqa: BLE001 - report the AWS error type only
        raise LogsUnavailable(f"token unavailable ({type(error).__name__})") from None
    if not token:
        raise LogsUnavailable("token missing")
    if not _LOKI_TOKEN.match(token):
        raise LogsUnavailable("token malformed")  # checked so it never reaches a header or an error text

    end = alarm_time.replace(second=0, microsecond=0) + timedelta(minutes=1)
    start = end - timedelta(minutes=WINDOW_MINUTES + 1)
    query = urllib.parse.urlencode({
        "query": LOG_QUERY,
        "start": int(start.timestamp()) * 10**9,
        "end": int(end.timestamp()) * 10**9,
        "limit": LOG_LIMIT,
        "direction": "backward",
    })
    auth = base64.b64encode(f"{user}:{token}".encode()).decode()
    request = urllib.request.Request(
        # The owner may paste the push URL (…/loki/api/v1/push); only its base is used.
        f"{url.split('/loki/', 1)[0].rstrip('/')}/loki/api/v1/query_range?{query}",
        headers={"Authorization": f"Basic {auth}", "User-Agent": "collab-editor-oncall"},
    )
    data = json.loads(loki_get(request, opener=None if opener is urllib.request.urlopen else opener))
    lines = [value[1] for stream in data["data"]["result"] for value in stream.get("values", [])]
    return summarize_log_lines(lines[:LOG_LIMIT], truncated=len(lines) >= LOG_LIMIT)


class _RefuseRedirect(urllib.request.HTTPRedirectHandler):
    """#135: urllib would resend the Authorization header (the Grafana token) to the redirect target,
    even another host over plain http. Never follow: the 3xx surfaces as an HTTPError instead."""

    def redirect_request(self, *args, **kwargs):
        return None


class _Sockets:
    """#137: the sockets of one Loki call, so the caller can end the worker at the deadline.

    Each socket is held as a dup of its descriptor: shutting a dup down ends the connection for every
    descriptor of it, and stays valid after TLS has taken over the original socket object. A socket that
    connects after `close()` is shut down at once."""

    def __init__(self):
        self._lock = threading.Lock()
        self._dups: list = []
        self._closed = False

    def add(self, sock) -> None:
        dup = socket.socket(fileno=os.dup(sock.fileno()))
        with self._lock:
            if not self._closed:
                self._dups.append(dup)
                return
        _shut(dup)

    def close(self) -> None:
        with self._lock:
            self._closed = True
            dups, self._dups = self._dups, []
        for dup in dups:
            _shut(dup)


def _shut(dup) -> None:
    try:
        dup.shutdown(socket.SHUT_RDWR)  # a read blocked in the worker returns at once
    except OSError:
        pass  # already disconnected
    dup.close()


def _tracked(connection_class, sockets: _Sockets):
    class Tracked(connection_class):
        def __init__(self, *args, **kwargs):
            super().__init__(*args, **kwargs)
            create = self._create_connection

            def create_tracked(*a, **k):
                sock = create(*a, **k)
                sockets.add(sock)  # before TLS, so a dripped handshake is cut off too
                return sock

            self._create_connection = create_tracked

    return Tracked


class _TrackedHTTP(urllib.request.HTTPHandler):
    def __init__(self, sockets: _Sockets):
        super().__init__()
        self._class = _tracked(http.client.HTTPConnection, sockets)

    def http_open(self, req):
        return self.do_open(self._class, req)


class _TrackedHTTPS(urllib.request.HTTPSHandler):
    def __init__(self, sockets: _Sockets):
        super().__init__()
        self._class = _tracked(http.client.HTTPSConnection, sockets)

    def https_open(self, req):
        return self.do_open(self._class, req, context=self._context)


def _loki_opener(sockets: _Sockets):
    return urllib.request.build_opener(_RefuseRedirect, _TrackedHTTP(sockets), _TrackedHTTPS(sockets)).open


def loki_get(request, *, opener=None, budget: float = LOKI_TIMEOUT, max_bytes: int = LOKI_MAX_BYTES) -> bytes:
    """The Loki response body, read without following redirects (#135), within `budget` seconds in total
    however slowly the server sends (#136), and at most `max_bytes` long.

    Socket timeouts apply per read, and connect, TLS, the status line and the headers are read inside
    urlopen, so a server dripping its headers could outlast the budget. The whole call therefore runs in a
    worker thread. At the deadline the caller shuts the call's sockets down (#137), so a worker blocked on
    a read fails at once and exits instead of living on in a reused Lambda container. The worker only
    writes into its own local `outcome`, which nothing reads after the deadline."""
    deadline = time.monotonic() + budget
    outcome: dict = {}
    sockets = _Sockets()
    open_url = opener or _loki_opener(sockets)

    def work():
        try:
            outcome["body"] = _loki_read(request, open_url, deadline, budget, max_bytes)
        except BaseException as error:  # noqa: BLE001 - re-raised in the caller below
            outcome["error"] = error

    worker = threading.Thread(target=work, name="loki-get", daemon=True)
    worker.start()
    try:
        worker.join(max(deadline - time.monotonic(), 0))
    finally:
        sockets.close()  # ends a worker still blocked on the network; frees the dups either way
    if worker.is_alive():
        raise TimeoutError("Loki deadline")
    if "error" in outcome:
        raise outcome["error"]
    return outcome["body"]


def _loki_read(request, open_url, deadline: float, budget: float, max_bytes: int) -> bytes:
    with open_url(request, timeout=budget) as response:
        read1 = getattr(response, "read1", None)
        if read1 is None:  # a test double without a socket
            body = response.read(max_bytes + 1)
        else:
            chunks, size = [], 0
            while size <= max_bytes:
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    raise TimeoutError("Loki deadline")
                _set_read_timeout(response, remaining)  # one read can never outlast the deadline
                chunk = read1(65536)
                if not chunk:
                    break
                chunks.append(chunk)
                size += len(chunk)
            body = b"".join(chunks)
    if len(body) > max_bytes:
        raise LogsUnavailable("response too large")
    if time.monotonic() > deadline:
        raise TimeoutError("Loki deadline")
    return body


def _set_read_timeout(response, seconds: float) -> None:
    sock = getattr(getattr(getattr(response, "fp", None), "raw", None), "_sock", None)
    if sock is not None:
        sock.settimeout(max(seconds, 0.001))


def summarize_log_lines(lines: list, *, truncated: bool) -> dict:
    counts: dict = {}
    trace_ids: list = []
    for text in lines:
        try:
            record = json.loads(text)
        except (TypeError, ValueError):
            record = None
        if not isinstance(record, dict):
            record = {}
        route, status = record.get("route"), record.get("status")
        if isinstance(route, str) and _ROUTE.match(route) and isinstance(status, int) and 100 <= status <= 599:
            key = f"{route} {status}"
        else:
            key = "other"
        counts[key] = counts.get(key, 0) + 1
        trace_id = record.get("trace_id")
        if isinstance(trace_id, str) and _TRACE_ID.match(trace_id) and trace_id not in trace_ids and len(trace_ids) < 3:
            trace_ids.append(trace_id)
    top = sorted(counts.items(), key=lambda item: (item[0] == "other", -item[1]))[:6]
    return {"error_records": len(lines), "by_route_status": dict(top), "trace_ids": trace_ids, "truncated": truncated}


def _describe_logs(error: Exception) -> str:
    if isinstance(error, urllib.error.HTTPError):
        return f"Loki HTTP {error.code}"
    if isinstance(error, TimeoutError) or isinstance(getattr(error, "reason", None), TimeoutError):
        return "timeout"
    return type(error).__name__


def production_deploys(repo: str, opener, limit: int = 3) -> list:
    """Deploys that actually reached production, from GitHub deployments of the "production"
    environment (created by the deploy-prod job). The start time is when the deploy really began
    (its first in_progress status), not when the workflow run was created, which can be hours
    earlier because the job waits for approval."""
    deploys = []
    for deployment in _github(f"/repos/{repo}/deployments?environment=production&per_page=5", opener):
        statuses = _github(f"/repos/{repo}/deployments/{deployment['id']}/statuses?per_page=20", opener)
        # Only a job that really started gets an in_progress status; a run that waits for
        # approval, was rejected, skipped or cancelled before starting never does.
        started_statuses = [s for s in statuses if s.get("state") == "in_progress"]
        if not started_statuses:
            continue
        started = min(started_statuses, key=lambda s: s["created_at"])
        latest = max(statuses, key=lambda s: s["created_at"])
        deploys.append(
            {
                "sha": deployment["sha"][:7],
                "full_sha": deployment["sha"],
                "state": latest["state"],
                "started_at": started["created_at"],
                "url": latest.get("log_url") or latest.get("target_url") or "",
            }
        )
        if len(deploys) == limit:
            break
    return deploys


def recent_commits(repo: str, opener, limit: int = 5) -> list:
    data = _github(f"/repos/{repo}/commits?sha=main&per_page={limit}", opener)
    return [
        {
            "sha": item["sha"][:7],
            "full_sha": item["sha"],
            "message": (item["commit"]["message"].splitlines() or [""])[0][:100],
            "author": item["commit"]["author"]["name"],
            "date": item["commit"]["author"]["date"],
        }
        for item in data
    ]


def suspect_deploy(alarm_time: datetime, deploys: list, minutes: int) -> dict | None:
    for deploy in deploys:
        if timedelta(0) <= alarm_time - parse_time(deploy["started_at"]) <= timedelta(minutes=minutes):
            return deploy
    return None


def deploy_diff(repo: str, alarm_time: datetime, evidence: Evidence, opener, minutes: int = 30) -> tuple:
    """Files changed by the suspected (or newest) production deploy against the deploy before it."""
    deploys = evidence.deploys
    if deploys:
        target = suspect_deploy(alarm_time, deploys, minutes) or deploys[0]
        index = deploys.index(target)
        if index + 1 < len(deploys) and deploys[index + 1]["full_sha"] != target["full_sha"]:
            base = deploys[index + 1]
            data = _github(f"/repos/{repo}/compare/{base['full_sha']}...{target['full_sha']}", opener)
            return f"deploy {base['sha']}..{target['sha']}", _files(data.get("files") or [])
        data = _github(f"/repos/{repo}/commits/{target['full_sha']}", opener)
        return f"commit {target['sha']} (deployed)", _files(data.get("files") or [])
    if evidence.commits:
        newest = evidence.commits[0]
        data = _github(f"/repos/{repo}/commits/{newest['full_sha']}", opener)
        return f"newest commit {newest['sha']} (no production deploy found)", _files(data.get("files") or [])
    return "", []


def _files(files: list, limit: int = 10) -> list:
    listed = [f"{item['filename']} (+{item.get('additions', 0)} -{item.get('deletions', 0)})" for item in files[:limit]]
    if len(files) > limit:
        listed.append(f"… and {len(files) - limit} more")
    return listed


def _github(path: str, opener, timeout: float = GITHUB_TIMEOUT):
    # The repository is public: unauthenticated, read-only GET requests are enough.
    request = urllib.request.Request(
        f"https://api.github.com{path}",
        headers={"Accept": "application/vnd.github+json", "User-Agent": "collab-editor-oncall"},
    )
    with opener(request, timeout=timeout) as response:
        return json.loads(response.read())


def _describe(error: Exception) -> str:
    if isinstance(error, urllib.error.HTTPError):
        return f"GitHub HTTP {error.code}"
    return type(error).__name__


def parse_time(value: str) -> datetime:
    """CloudWatch uses 2026-12-10T20:15:00.123+0000; GitHub uses 2026-12-10T20:15:00Z.
    A missing or unreadable time falls back to the current (processing) time."""
    return parse_time_or_none(value) or datetime.now(timezone.utc)


def parse_time_or_none(value: str) -> datetime | None:
    value = (value or "").strip()
    for fmt in ("%Y-%m-%dT%H:%M:%S.%f%z", "%Y-%m-%dT%H:%M:%S%z"):
        try:
            return datetime.strptime(value.replace("Z", "+0000"), fmt)
        except ValueError:
            continue
    return None

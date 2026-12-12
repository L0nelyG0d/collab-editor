"""Read-only evidence for an alarm: recent ALB metrics, production deploys and their diff, recent commits.

Every source is optional: a failure is recorded in `errors` and the rest still works,
so a broken source never stops the alert itself.
"""

import json
import urllib.error
import urllib.request
from dataclasses import dataclass, field
from datetime import datetime, timedelta, timezone

import awsclient

WINDOW_MINUTES = 15
GITHUB_TIMEOUT = 3.0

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

    def to_dict(self) -> dict:
        return {
            "metrics_last_15_min": self.metrics,
            "recent_commits": [{k: v for k, v in c.items() if k != "full_sha"} for c in self.commits],
            "recent_production_deploys": [{k: v for k, v in d.items() if k != "full_sha"} for d in self.deploys],
            "changed_files": {"what": self.diff_label, "files": self.changed_files},
            "unavailable": self.errors,
        }


def collect(alarm_time: datetime, config: dict, *, cloudwatch=None, opener=urllib.request.urlopen) -> Evidence:
    evidence = Evidence()
    try:
        evidence.metrics = alb_metrics(alarm_time, config, cloudwatch)
    except Exception as error:  # noqa: BLE001 - evidence is best effort
        evidence.errors.append(f"metrics: {type(error).__name__}")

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

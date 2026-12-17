"""Turn alarm evidence into a short diagnostic packet: rule-based findings, optionally an AI summary."""

from datetime import datetime

from evidence import Evidence, suspect_deploy

DEPLOY_SUSPECT_MINUTES = 30
ROLLBACK = "helm -n collab-prod rollback collab-editor"
HISTORY = "helm -n collab-prod history collab-editor"


def _max(values):
    return max(values) if values else None


def _kind(alarm_name: str) -> str:
    # "-canary-down" also ends with "-down", so it comes first.
    for suffix, kind in (("-canary-silent", "canary-silent"), ("-canary-down", "canary"), ("-down", "down"), ("-5xx-rate", "5xx"), ("-latency-p95", "latency")):
        if alarm_name.endswith(suffix):
            return kind
    return "other"


def findings(alarm_name: str, alarm_time: datetime, evidence: Evidence) -> dict:
    """Deterministic diagnosis. Returns {"cause", "endpoint", "actions", "suspect_deploy"}.

    The alarm type decides the rule first, so a latency alarm with one stray 5xx is still
    diagnosed as latency."""
    m = evidence.metrics
    healthy = m.get("healthy") or []
    requests = sum(m.get("requests") or [])
    target5xx = sum(m.get("target5xx") or [])
    elb5xx = sum(m.get("elb5xx") or [])
    p95 = _max(m.get("p95"))
    kind = _kind(alarm_name)
    actions = []

    if kind == "canary":
        cause = ("The public /healthz does not answer 200 in time: the prod pods are down, the database is unreachable "
                 "or slow (503 or no answer from /healthz), or the ingress, DNS or certificate is broken.")
        endpoint = "all routes (probe of the public /healthz)"
        actions.append("open /healthz: 503 means the app or its database, 502/504 means no pod answers, no answer at all means DNS, the certificate or the load balancer")
        actions.append("kubectl -n collab-prod get pods; look for CrashLoopBackOff, OOMKilled, ImagePullBackOff")
    elif kind == "canary-silent":
        cause = "The canary published no probe results, so a production outage would page minutes later. This is not an outage by itself."
        endpoint = "monitoring only (the canary Lambda)"
        actions.append("open /healthz to make sure that production is up")
        actions.append("aws logs tail /aws/lambda/collab-editor-prod-canary --since 15m; check that its EventBridge rule is enabled")
    elif kind == "down" or (kind == "other" and healthy and min(healthy) < 1):
        cause = "No healthy target: the prod pods are down or /healthz fails (503 from /healthz means the database is unreachable)."
        endpoint = "all routes (health check /healthz)"
        actions.append("kubectl -n collab-prod get pods; look for CrashLoopBackOff, OOMKilled, ImagePullBackOff")
    elif kind == "latency":
        cause = (
            f"Slow responses: p95 up to {p95:.2f}s. Likely CPU or memory pressure on the node or slow database queries."
            if p95 is not None
            else "Slow responses (no latency datapoints in the evidence window)."
        )
        endpoint = "API routes behind the ALB"
        actions.append("kubectl -n collab-prod top pods; check RDS CPU and connections")
    elif target5xx > 0 and target5xx >= elb5xx:
        cause = f"The application returns 5xx ({int(target5xx)} of {int(requests)} requests in 15 min)."
        endpoint = "API routes behind the ALB (per-route data needs ALB access logs)"
        actions.append("kubectl -n collab-prod logs deploy/collab-editor --since=15m")
    elif elb5xx > 0:
        if healthy and min(healthy) < 1:
            cause = f"The load balancer returns 5xx ({int(elb5xx)} in 15 min) and had no healthy target: pods down."
        else:
            cause = f"The load balancer returns 5xx ({int(elb5xx)} in 15 min): pods restarting or not reachable."
        endpoint = "all routes"
        actions.append("kubectl -n collab-prod get pods and describe the restarting one")
    else:
        cause = "No clear signal in the ALB metrics of the last 15 minutes."
        endpoint = "unknown"
        actions.append("open the alarm in the AWS console and compare with the Runbook in _docs/alerts.md")

    suspect = suspect_deploy(alarm_time, evidence.deploys, DEPLOY_SUSPECT_MINUTES)
    if suspect and suspect["state"] in ("success", "in_progress", "inactive"):
        actions.insert(
            0,
            f"production deploy {suspect['sha']} started at {suspect['started_at']}, shortly before the alarm: "
            f"if it is the cause, roll back with `{ROLLBACK}`",
        )
    elif suspect:
        # deploy-eks.sh runs helm with --rollback-on-failure: a failed deploy has already been
        # rolled back, and another rollback would return to the failed revision.
        actions.insert(
            0,
            f"production deploy {suspect['sha']} started at {suspect['started_at']} and ended in {suspect['state']}; "
            f"helm has probably restored the previous release already. Check `{HISTORY}` before rolling back",
        )
    result = {"cause": cause, "endpoint": endpoint, "actions": actions, "suspect_deploy": suspect}
    if kind == "canary":
        # #369: this alarm is faster than its evidence. Said in the packet and to the AI summary.
        result["metrics_note"] = "the ALB numbers lag about 3 minutes and may still look healthy"
    return result


def format_packet(result: dict, evidence: Evidence, ai_summary: str | None) -> str:
    lines = ["🩺 Diagnosis (read-only)"]
    if ai_summary:
        lines.append("AI summary:")
        lines.append(ai_summary.strip())
        lines.append("")
    lines.append(f"Suspected cause: {result['cause']}")
    lines.append(f"Affected: {result['endpoint']}")
    m = evidence.metrics
    if m:
        lines.append(
            "Last 15 min: requests {r}, target 5xx {t}, ALB 5xx {e}, p95 max {p}, healthy min {h}".format(
                r=int(sum(m.get("requests") or [])),
                t=int(sum(m.get("target5xx") or [])),
                e=int(sum(m.get("elb5xx") or [])),
                p=f"{_max(m.get('p95')):.2f}s" if m.get("p95") else "n/a",
                h=int(min(m["healthy"])) if m.get("healthy") else "n/a",
            )
        )
        if result.get("metrics_note"):
            lines.append(f"Note: {result['metrics_note']}")
    if evidence.deploys:
        newest = evidence.deploys[0]
        lines.append(f"Last production deploy: {newest['sha']} {newest['state']}, started {newest['started_at']}")
    if evidence.commits:
        newest = evidence.commits[0]
        lines.append(f"Newest commit on main: {newest['sha']} {newest['message']} ({newest['author']})")
    if evidence.changed_files:
        lines.append(f"Changed in {evidence.diff_label}: " + ", ".join(evidence.changed_files[:6]))
    if evidence.logs:
        logs = evidence.logs
        routes = ", ".join(f"{key} ×{count}" for key, count in logs["by_route_status"].items())
        more = "+" if logs.get("truncated") else ""
        line = f"App error logs (15 min): {logs['error_records']}{more} error records"
        lines.append(line + (f"; {routes}" if routes else ""))
        if logs["trace_ids"]:
            lines.append("Trace IDs: " + ", ".join(logs["trace_ids"]))
    elif evidence.logs_note:
        lines.append(f"Logs unavailable: {evidence.logs_note}")
    lines.append("Next steps:")
    lines.extend(f"• {action}" for action in result["actions"])
    if evidence.errors:
        lines.append("Unavailable: " + "; ".join(evidence.errors))
    return "\n".join(lines)

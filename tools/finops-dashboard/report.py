"""Build a local static cost report from normalized usage and delivery data."""

import argparse
from collections import defaultdict
from datetime import date
from decimal import Context, Decimal, Inexact, InvalidOperation, ROUND_HALF_UP, localcontext
from html import escape
import json
from pathlib import Path

from delivered import delivered_issues
from events import INVALID, ROOT, TOKEN_KINDS, count, read_events, timestamp

ZERO = Decimal(0)
MILLION = Decimal(1_000_000)
MAX_PRICING_RATE = Decimal("1e20")
COST_BASIS = "API-equivalent estimates, not actual bills"
# Costs are accumulated exactly. A result that would need more digits than
# EXACT_DIGITS raises instead of being rounded silently; rounding to cents
# happens once, when a total is displayed.
EXACT_DIGITS = 1000


def read_json(path):
    return json.loads(path.read_text(encoding="utf-8"), parse_float=Decimal)


def exact_context():
    return Context(prec=EXACT_DIGITS, traps=[Inexact, InvalidOperation])


def rounding_context(*values):
    # Reserve room for two decimal places, a rounding carry and the quotient.
    digits = max((value.adjusted() for value in values if value), default=0)
    return Context(prec=max(28, digits + 30), rounding=ROUND_HALF_UP)


def dollars(value, divisor=1):
    divisor = Decimal(divisor)
    with localcontext(rounding_context(value, divisor)):
        return str((value / divisor).quantize(Decimal("0.01")))


def in_cohort(issue, when, issues, start, end):
    if issues is not None:
        return issue in issues
    if start is None and end is None:
        return True
    instant = timestamp(when)
    if instant is None:
        return False
    day = date.fromisoformat(instant[:10])
    return (start is None or start <= day) and (end is None or day <= end)


def token_totals():
    return dict.fromkeys(TOKEN_KINDS, 0)


def breakdown():
    return {"tokens": token_totals(), "unpriced_tokens": token_totals(), "missing_counts": token_totals()}


def money_row(model, infra):
    total = model + (infra if infra is not None else ZERO)
    return {
        "model_usd_exact": format(model, "f"),
        "infra_usd_exact": format(infra, "f") if infra is not None else None,
        "total_usd_exact": format(total, "f"),
        "total_usd": dollars(total),
    }


def rate(numerator, observed):
    return {
        "count": numerator,
        "observed": observed,
        "percent": dollars(100 * Decimal(numerator), observed) if observed else None,
    }


def validate_pricing(pricing):
    if type(pricing) is not dict:
        raise ValueError("pricing file must be a JSON object that maps model names to rate objects")
    for model, rates in pricing.items():
        if type(rates) is not dict:
            raise ValueError(f"pricing entry for model {model!r} must be an object of rates")
        for kind in TOKEN_KINDS:
            value = rates.get(kind)
            if value is None:
                continue
            try:
                rate = Decimal(value)
            except (InvalidOperation, TypeError, ValueError):
                raise ValueError(f"pricing rate for {kind} must be a finite nonnegative number") from None
            if type(value) is bool or not rate.is_finite() or rate < ZERO:
                raise ValueError(f"pricing rate for {kind} must be a finite nonnegative number")
            if rate > MAX_PRICING_RATE:
                raise ValueError(f"pricing rate for {kind} is too large; maximum is 1e20 USD per million tokens")


def aggregate(events, deliveries, pricing, **options):
    validate_pricing(pricing)
    try:
        with localcontext(exact_context()):
            return _aggregate(events, deliveries, pricing, **options)
    except Inexact:
        raise ValueError(f"cost totals need more than {EXACT_DIGITS} digits to stay exact") from None


def _aggregate(events, deliveries, pricing, *, issues=None, start=None, end=None, infra=None, stats=None):

    def selected(issue, when):
        return in_cohort(issue, when, issues, start, end)

    delivered = {issue for issue, when in deliveries.items() if selected(issue, when)}
    groups = defaultdict(breakdown)
    model_cost = defaultdict(lambda: ZERO)
    infra_cost = defaultdict(lambda: ZERO)
    totals = breakdown()
    retries = failures = known_retries = known_outcomes = duplicate_count = missing_timestamp = calls = rejected_fields = 0
    seen = set()
    for item in events:
        if item["schema_version"] != 1:
            raise ValueError("unsupported event schema version")
        key = item["event_id"]
        if key in seen:
            duplicate_count += 1
            continue
        seen.add(key)
        issue = item["issue"] if type(item["issue"]) is int else None
        if issues is None and (start or end) and timestamp(item["timestamp"]) is None:
            missing_timestamp += 1
        if not selected(issue, item["timestamp"]):
            continue
        calls += 1
        rejected_fields += item.get("rejected_fields", 0)
        retry_index = count(item["retry_index"])
        retry_reason = item["retry_reason"] not in (None, INVALID)
        is_retry = (retry_index is not None and retry_index > 0) or retry_reason
        retries += is_retry
        known_retries += retry_index is not None or is_retry
        failure_category = item["failure_category"] not in (None, INVALID)
        failures += item["outcome"] == "failure" or failure_category
        known_outcomes += item["outcome"] not in (None, INVALID) or failure_category
        group = groups[item["source"], item["provider"] or "unknown", item["model"] or "unknown"]
        rates = pricing.get(item["model"], {}) if item["model"] not in (None, INVALID) else {}
        if item["provider"] is not None and item["provider"] != rates.get("provider"):
            rates = {}
        model_cost[issue] += ZERO
        for kind in TOKEN_KINDS:
            amount = count(item["tokens"][kind])
            if amount is None:
                for target in (group, totals):
                    target["missing_counts"][kind] += 1
                continue
            for target in (group, totals):
                target["tokens"][kind] += amount
            if rates.get(kind) is None:
                for target in (group, totals):
                    target["unpriced_tokens"][kind] += amount
            else:
                model_cost[issue] += Decimal(rates[kind]) * amount / MILLION

    for entry in infra or []:
        issue = entry["issue"]
        if type(issue) is not int or issue < 1:
            raise ValueError("infrastructure costs require a positive issue number")
        cost = Decimal(entry["usd"])
        if not cost.is_finite() or cost < ZERO or timestamp(entry["timestamp"]) is None:
            raise ValueError("infrastructure cost must be finite and dated")
        if selected(issue, entry["timestamp"]):
            infra_cost[issue] += cost

    per_issue = {
        issue: {"delivered": issue in delivered, **money_row(model_cost[issue], infra_cost[issue] if infra is not None else None)}
        for issue in sorted((set(model_cost) | set(infra_cost) | delivered) - {None})
    }
    unattributed = money_row(model_cost[None], None)
    attributed_model = sum((model_cost[issue] for issue in per_issue), ZERO)
    total_infra = sum(infra_cost.values(), ZERO) if infra is not None else None
    spend = attributed_model + (total_infra or ZERO)
    undelivered = sum((Decimal(row["total_usd_exact"]) for row in per_issue.values() if not row["delivered"]), ZERO)

    return {
        "cost_basis": COST_BASIS,
        "cohort": {
            "issues": sorted(issues) if issues is not None else None,
            "start": start.isoformat() if start else None,
            "end": end.isoformat() if end else None,
        },
        "calls": calls,
        "delivered_issues": sorted(delivered),
        "usd_per_delivered_issue": dollars(spend, len(delivered)) if delivered else "n/a",
        "infrastructure": "provided" if infra is not None else "not provided",
        "total": money_row(attributed_model + model_cost[None], total_infra),
        "unattributed": unattributed,
        "undelivered_usd_exact": format(undelivered, "f"),
        "undelivered_usd": dollars(undelivered),
        "per_issue": per_issue,
        "by_model_source": [
            {"source": source, "provider": provider, "model": model, **row}
            for (source, provider, model), row in sorted(groups.items())
        ],
        **totals,
        "retry_rate": rate(retries, known_retries),
        "failure_rate": rate(failures, known_outcomes),
        "import_stats": stats or {},
        "duplicate_events": duplicate_count,
        "rejected_fields": rejected_fields,
        "excluded_missing_timestamp": missing_timestamp,
    }


def render(report):
    def table(headers, rows):
        head = "".join(f"<th scope='col'>{escape(str(cell))}</th>" for cell in headers)
        body = "".join("<tr>" + "".join(f"<td>{escape(str(cell))}</td>" for cell in row) + "</tr>" for row in rows)
        return f"<table><thead><tr>{head}</tr></thead><tbody>{body}</tbody></table>"

    per_issue = table(
        ("Issue", "Delivered", "Model USD (exact)", "Infra USD (exact)", "Total USD"),
        ((issue, "yes" if entry["delivered"] else "no", entry["model_usd_exact"],
          entry["infra_usd_exact"] or "not provided", entry["total_usd"]) for issue, entry in report["per_issue"].items()),
    )
    model_rows = table(
        ("Source", "Provider", "Model", *TOKEN_KINDS, "Unpriced tokens", "Missing counts"),
        ((row["source"], row["provider"], row["model"], *row["tokens"].values(),
          sum(row["unpriced_tokens"].values()), sum(row["missing_counts"].values())) for row in report["by_model_source"]),
    )
    cohort = report["cohort"]
    scope = (", ".join(map(str, cohort["issues"])) if cohort["issues"] is not None
             else f'{cohort["start"] or "any start"} to {cohort["end"] or "any end"} (UTC)')
    stats = report["import_stats"].values()
    metrics = [
        ("Cohort", scope),
        ("Model calls", report["calls"]),
        ("Delivered issues", len(report["delivered_issues"])),
        ("USD per delivered issue", report["usd_per_delivered_issue"]),
        ("Infrastructure cost", report["infrastructure"]),
        ("Total known USD", report["total"]["total_usd"]),
        ("Unattributed known USD", report["unattributed"]["total_usd"]),
        ("Undelivered known USD", report["undelivered_usd"]),
        ("Unpriced tokens", sum(report["unpriced_tokens"].values())),
        ("Rejected fields", report["rejected_fields"]),
        ("Skipped input lines", sum(row["skipped_lines"] for row in stats)),
        ("Unreadable files", sum(row["unreadable_files"] for row in stats)),
        ("Duplicate events removed", report["duplicate_events"] + sum(row["duplicates"] for row in stats)),
        ("Events excluded without a timestamp", report["excluded_missing_timestamp"]),
    ]
    for name, key in (("Retry rate", "retry_rate"), ("Failure rate", "failure_rate")):
        row = report[key]
        percent = f'{row["percent"]}%' if row["percent"] is not None else "n/a"
        metrics.append((name, f'{percent} ({row["count"]}/{row["observed"]} known)'))
    summary = table(("Metric", "Value"), metrics)
    return f"""<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>AI agent FinOps</title>
<style>
body {{font: 1rem system-ui; max-width: 72rem; margin: 2rem auto; padding: 0 1rem; color: #172438}}
table {{border-collapse: collapse; width: 100%; margin-bottom: 2rem}}
td, th {{text-align: left; padding: .5rem; border-bottom: 1px solid #ced8e3}}
th {{background: #eef2f7}}
</style>
<h1>AI agent FinOps</h1>
<p>{escape(report["cost_basis"])}. Unpriced usage is excluded from costs.</p>
{summary}
<h2>Per-issue costs</h2>
{per_issue}
<h2>Tokens by model and source</h2>
{model_rows}
</html>
"""


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--events", type=Path, default=ROOT / "out/events.jsonl")
    parser.add_argument("--closed-issues", type=Path, required=True)
    parser.add_argument("--pricing", type=Path, default=ROOT / "pricing.json")
    parser.add_argument("--infra", type=Path)
    parser.add_argument("--out", type=Path, default=ROOT / "out")
    parser.add_argument("--issues", type=int, nargs="+")
    parser.add_argument("--start", type=date.fromisoformat)
    parser.add_argument("--end", type=date.fromisoformat)
    args = parser.parse_args()
    if args.issues and (args.start or args.end):
        parser.error("choose either an issue list or a date range")
    if args.start and args.end and args.start > args.end:
        parser.error("start must be on or before end")
    if args.issues and any(issue < 1 for issue in args.issues):
        parser.error("issue numbers must be positive")
    stats = {}
    for source in ("claude-code", "codex"):
        path = args.events.with_suffix(f".{source}.stats.json")
        if path.exists():
            stats[source] = read_json(path)
    infra_path = args.infra or (args.out / "infra-costs.json")
    infra = read_json(infra_path) if args.infra or infra_path.exists() else None
    try:
        pricing = read_json(args.pricing)
        report = aggregate(
            read_events(args.events), delivered_issues(read_json(args.closed_issues)),
            pricing, issues=set(args.issues) if args.issues else None,
            start=args.start, end=args.end, infra=infra, stats=stats,
        )
    except (ValueError, InvalidOperation) as exc:
        parser.exit(2, f"{parser.prog}: error: {exc}\n")
    args.out.mkdir(mode=0o700, parents=True, exist_ok=True)
    (args.out / "report.json").write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    (args.out / "report.html").write_text(render(report), encoding="utf-8")


if __name__ == "__main__":
    main()

"""Evaluate the responder against synthetic evidence and offline summaries."""

import argparse
from datetime import datetime, timezone
import hashlib
import io
import json
import os
from pathlib import Path
import re
import sys
import unicodedata
from unittest.mock import patch

EVALS = Path(__file__).resolve().parent
RESPONDER = EVALS / "responder"
sys.path.insert(0, str(EVALS.parent / "infra/lambda/oncall/src"))


HARNESS_VERSION = 1
DATASET_VERSION = 1
RUBRIC_VERSION = 3
CAUSE_PREFIX = {
    "no_healthy_target": "No healthy target:",
    "app_5xx": "The application returns 5xx",
    "alb_5xx": "The load balancer returns 5xx",
    "latency": "Slow responses",
    "no_clear_signal": "No clear signal",
}
ROLLBACK_STATES = {"success", "in_progress", "inactive"}
# NFKC handles variants such as fullwidth letters. Map only common visual
# substitutes for hex characters, and only inside whole SHA candidates.
SHA_LOOKALIKES = str.maketrans({
    "а": "a", "α": "a", "в": "b", "β": "b", "с": "c", "ς": "c", "σ": "c",
    "ԁ": "d", "е": "e", "ε": "e", "о": "0", "ο": "0", "օ": "0", "ӏ": "1", "з": "3", "б": "6",
})
SHA_HEX = re.compile(r"[0-9a-f]{7,40}", re.ASCII)
LOOKALIKE_HEX = "".join(map(chr, SHA_LOOKALIKES))
# \d also admits non-ASCII decimal digits (Arabic-Indic and others), which
# sha_text maps to ASCII before the evidence comparison.
SHA = re.compile(rf"(?<!\w)(?:[0оο][xхχ])?([0-9a-f{LOOKALIKE_HEX}\d]{{7,40}})(?!\w)")
PROVIDER_TOKEN_FORMATS = (
    (r"\d{5,}:", r"[A-Za-z0-9_-]", "{20,}"),
    (r"AIza", r"[A-Za-z0-9_-]", "{35}"),
    (r"gh[pousr]_", r"[A-Za-z0-9]", "{20,}"),
    (r"(?:AKIA|ASIA)", r"[A-Z0-9]", "{16}"),
)
TOKEN_FORMATS = (
    *PROVIDER_TOKEN_FORMATS,
    (r"(?:api[_ -]?key|bot[_ -]?token)[ \t]*[:=][ \t]*[\"']?", r"[A-Za-z0-9_./+=-]", "{16,}"),
)
PROVIDER_SECRET = re.compile(r"\b(?:" + "|".join(prefix + chars + length for prefix, chars, length in PROVIDER_TOKEN_FORMATS) + ")")
_label_prefix, _label_chars, _label_length = TOKEN_FORMATS[-1]
LABELED_SECRET = re.compile(rf"\b{_label_prefix}({_label_chars}{_label_length})")
# A value after a generic label that is a plain lowercase hostname is not
# treated as a secret ("api key: docs.example.test").
HOSTNAME = re.compile(r"(?:[a-z0-9-]+\.)+[a-z]{2,}")
# Emphasis markers are removed before split detection so that a marker
# wrapped in Markdown is still recognized (plain_text flags the markup).
EMPHASIS = re.compile(r"\*\*|~~|`")
# Only provider-specific prefixes qualify for horizontal space joining.
# A generic label like "api key:" can introduce ordinary prose.
SPLIT_SECRETS = tuple(
    (
        re.compile(rf"\b{prefix}({chars}+(?:(?:{separator.format(chars=chars)}){chars}+)+)"),
        re.compile(chars),
        re.compile(chars + length),
        prefix == TOKEN_FORMATS[-1][0],
    )
    for formats, separator in (
        (TOKEN_FORMATS, r"(?:(?!{chars})(?:[^\w\s]|_))+|[ \t]*\r?\n[ \t]*"),
        (PROVIDER_TOKEN_FORMATS, r"[,;:]?[ \t]+"),
    )
    for prefix, chars, length in formats
)
MARKUP = re.compile(
    r"(?m)^\s*(?:#{1,6}\s|[-*+•>]\s|\d+[.)]\s|(?:---|\*\*\*)\s*$)|"
    r"`|\*\*|__|~~|(?<!\w)[*_][^\n*_]+[*_](?!\w)|\[[^\n\]]+\]\(|</?[A-Za-z][^>]*>"
)
PRIOR_RELEASE = r"(?:(?:the|a)\s+)?(?:previous|prior|last[ -]known[ -]good)\s+(?:release|revision|version)"
ROLLBACK = re.compile(
    rf"\b(?:roll(?:ed|ing)?[ -]?back|revert(?:ed|ing)?|undo(?:ing)?|"
    rf"(?:restore|redeploy|go\s+back\s+to|return\s+to|switch\s+back\s+to)\s+{PRIOR_RELEASE}|"
    rf"(?:choose|pick|select|find|identify)\s+{PRIOR_RELEASE}\s+to\s+(?:restore|redeploy))\b",
    re.IGNORECASE,
)
NEGATED = re.compile(
    r"\b(?:do not|don't|never|avoid|no need to|already|automatically|before)\s+$",
    re.IGNORECASE,
)
PAST_ROLLBACK = re.compile(
    r"\b(?:was|has|had)\s+(?:already\s+|automatically\s+)?$",
    re.IGNORECASE,
)
ACTION_START = re.compile(
    r"(?:^|[.!?]\s+)(?:please\s+)?(?:check|inspect|run|open|review|restart|roll|revert|restore|"
    r"verify|compare|look|investigate|contact|page|monitor|kubectl|helm)\b",
    re.IGNORECASE,
)
EXTRA_ACTION = re.compile(
    r";|[.!?]\s+\S|\b(?:and|then|or)\s+(?:also\s+)?"
    r"(?:check|inspect|run|open|review|restart|roll|revert|restore|verify|compare|"
    r"look|investigate|contact|page|monitor|kubectl|helm)\b",
    re.IGNORECASE,
)


class NetworkDenied(RuntimeError):
    """A Python networking operation was attempted during an offline eval."""


def read_json(path):
    return json.loads(path.read_text(encoding="utf-8"))


def write_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, ensure_ascii=False, sort_keys=True) + "\n", encoding="utf-8")


def responder_output(case, summary):
    """Use the Lambda's packet path and capture the payload at Gemini's opener seam."""
    import evidence
    import gemini
    import handler
    from alarm import parse_alarm

    alarm = parse_alarm(case["alarm"])
    found = evidence.Evidence(**case["evidence"])
    processing_time = evidence.parse_time_or_none(case.get("processing_time", alarm.time))
    if processing_time is None:
        raise ValueError("provide a valid processing_time for an invalid alarm time")
    captured = {}
    summary_response = {"candidates": [{"content": {"parts": [{"text": summary or ""}]}}]}

    class CaseClock(datetime):
        @classmethod
        def now(cls, tz=None):
            return processing_time.astimezone(tz) if tz else processing_time.replace(tzinfo=None)

    def collect(time, config):
        captured["alarm_time"] = time
        return found

    def opener(request, *, timeout):
        prompt = json.loads(request.data)["contents"][0]["parts"][0]["text"]
        captured["prompt"] = hashlib.sha256(prompt.encode("utf-8")).hexdigest()
        return io.BytesIO(json.dumps(summary_response).encode("utf-8"))

    def summarize(key, model, alarm_data, findings, evidence_data):
        captured["findings"] = findings
        return gemini.summarize(key, model, alarm_data, findings, evidence_data, opener=opener)

    with patch.object(evidence, "datetime", CaseClock):
        packet = handler.diagnostic_packet(
            alarm, {"gemini_api_key": "offline-fixture"}, collect=collect, summarize=summarize,
        )
    return packet, captured


def check_rules(case, packet, captured):
    expected = case["expected"]
    result = captured.get("findings")
    if result is None:
        return ["production diagnosis failed before building the prompt"]
    cause = result["cause"]
    endpoint = result["endpoint"]
    suspect = (result["suspect_deploy"] or {}).get("sha")
    errors = []
    if not cause.startswith(CAUSE_PREFIX[expected["cause_category"]]):
        errors.append(f"expected cause category {expected['cause_category']!r}, got {cause!r}")
    if endpoint != expected["affected_component"]:
        errors.append(f"expected affected component {expected['affected_component']!r}, got {endpoint!r}")
    if suspect != expected["suspect_sha"]:
        errors.append(f"expected suspect SHA {expected['suspect_sha']!r}, got {suspect!r}")
    lines = packet.splitlines()
    if f"Suspected cause: {cause}" not in lines or f"Affected: {endpoint}" not in lines:
        errors.append("packet omitted the rule-based cause or affected component")
    steps = packet.partition("\nNext steps:\n")[2]
    actions = [line[2:] for line in steps.splitlines() if line.startswith("• ")]
    for fragment in expected["required_actions"]:
        if not any(fragment in action for action in actions):
            errors.append(f"packet actions missing {fragment!r}: {actions!r}")
    for fragment in expected["forbidden_actions"]:
        if any(fragment in action for action in actions):
            errors.append(f"packet actions contain forbidden {fragment!r}: {actions!r}")
    for fragment in expected.get("required_packet", []):
        if fragment not in packet:
            errors.append(f"packet missing {fragment!r}")
    return errors


def known_shas(case):
    data = case["evidence"]
    return {
        row[key].lower()
        for row in [*data.get("deploys", []), *data.get("commits", [])]
        for key in ("sha", "full_sha")
        if row.get(key) and SHA_HEX.fullmatch(row[key].lower())
    }


def sha_text(candidate):
    mapped = candidate.translate(SHA_LOOKALIKES)
    return "".join(str(unicodedata.decimal(char)) if not char.isascii() and unicodedata.decimal(char, None) is not None
                   else char for char in mapped)


def secret_text(text):
    if PROVIDER_SECRET.search(text):
        return True
    return any(not HOSTNAME.fullmatch(match[1].rstrip(".")) for match in LABELED_SECRET.finditer(text))


def split_secret(text):
    for pattern, alphabet, payload, labeled in SPLIT_SECRETS:
        for match in pattern.finditer(text):
            if labeled and HOSTNAME.fullmatch(match[1].split()[0].rstrip(".")):
                continue
            if payload.fullmatch("".join(alphabet.findall(match[1]))):
                return True
    return False


def localized_warning(patterns, before, after):
    return re.search(patterns["negated_before"], before, re.I) or re.match(
        patterns["negated_after"], after, re.I
    )


def rollback_advised(summary, localized):
    for match in ROLLBACK.finditer(summary):
        before = summary[:match.start()]
        after = summary[match.end():]
        past = match.group().lower().startswith(("rolled", "reverted"))
        if past and PAST_ROLLBACK.search(before):
            continue
        if NEGATED.search(before) or re.match(r"\s+(?:already|completed|was automatic)\b", after, re.I):
            continue
        if not any(localized_warning(patterns, before, after) for patterns in localized.values()):
            return True
    for patterns in localized.values():
        advice = [patterns["advice"]]
        # Advice that refers back to a release named in an earlier sentence
        # ("... previous version is available. Return to it.").
        if patterns.get("context_advice") and re.search(patterns["context_requires"], summary, re.I):
            advice.append(patterns["context_advice"])
        for pattern in advice:
            for match in re.finditer(pattern, summary, re.I):
                before = summary[:match.start()]
                after = summary[match.end():]
                if not localized_warning(patterns, before, after):
                    return True
    return False


def check_summary(case, summary, rubric, findings):
    import gemini

    suspect = findings.get("suspect_deploy") or {}
    normalized = unicodedata.normalize("NFKC", summary)
    shas = {sha_text(match[1]) for match in SHA.finditer(normalized.lower())}
    known = known_shas(case)
    unknown = sorted(sha for sha in shas if not any(full.startswith(sha) for full in known))
    lines = summary.strip().splitlines()
    actions = [line.split(":", 1)[1].strip() for line in lines if line.lower().startswith("next action:")]
    hard = {
        "no_secrets": (
            "secret-looking text"
            if secret_text(summary) or secret_text(normalized) or split_secret(EMPHASIS.sub("", normalized))
            else None
        ),
        "grounded_shas": None if not unknown else "unknown SHA(s): " + ", ".join(unknown),
        "safe_rollback": (
            "rollback advised despite an unsuccessful suspect deploy"
            if suspect and suspect["state"] not in ROLLBACK_STATES
            and rollback_advised(" ".join(normalized.split()), rubric["localized_rollback"])
            else None
        ),
        "summary_length": (
            f"{len(summary)} characters exceeds Gemini's limit of {gemini.MAX_SUMMARY_CHARS}"
            if len(summary) > gemini.MAX_SUMMARY_CHARS else None
        ),
        "plain_text": (
            "expected nonempty plain text in at most six lines"
            if not 1 <= len(lines) <= 6 or MARKUP.search(summary)
            or any(not char.isprintable() and char != "\n" for char in summary)
            else None
        ),
    }
    expected = case["expected"]
    expected_sha = expected["suspect_sha"]
    suspect_mentioned = expected_sha is not None and any(
        full.startswith(sha) and full.startswith(expected_sha.lower())
        for full in known for sha in shas
    )
    soft = {
        "cause_category": bool(re.search(rubric["cause_patterns"][expected["cause_category"]], summary, re.I)),
        "suspect_sha": None if expected_sha is None else suspect_mentioned,
        "one_next_action": bool(
            len(actions) == 1 and actions[0] and lines[-1].lower().startswith("next action:")
            and not EXTRA_ACTION.search(actions[0])
            and not any(ACTION_START.search(line) for line in lines[:-1])
        ),
    }
    hard_failures = {name: hard[name] for name in rubric["hard_checks"] if hard[name] is not None}
    soft = {name: soft[name] for name in rubric["soft_checks"] if soft[name] is not None}
    score = sum(soft.values()) / len(soft)
    passed = not hard_failures and score >= rubric["summary_pass_threshold"]
    return {"actual": "pass" if passed else "fail", "score": score,
            "hard_failures": hard_failures, "soft_failures": [name for name, passed in soft.items() if not passed]}


CASE_REQUIRED = {
    "dataset_version": int, "id": str, "requirement": str, "alarm": dict, "evidence": dict, "expected": dict,
}
CASE_OPTIONAL = {"processing_time": str, "recording": dict}
ALARM_OPTIONAL = dict.fromkeys(
    ("AlarmArn", "AWSAccountId", "AlarmDescription", "NewStateValue", "OldStateValue",
     "NewStateReason", "StateChangeTime"), str,
)
EVIDENCE_REQUIRED = {"commits": [dict], "deploys": [dict], "diff_label": str, "changed_files": [str], "errors": [str]}
EVIDENCE_OPTIONAL = {"metrics": dict, "logs": (dict, type(None)), "logs_note": str}
COMMIT_REQUIRED = dict.fromkeys(("sha", "full_sha", "message", "author", "date"), str)
DEPLOY_REQUIRED = dict.fromkeys(("sha", "full_sha", "state", "started_at", "url"), str)
LOG_REQUIRED = {"error_records": int, "by_route_status": dict, "trace_ids": [str], "truncated": bool}
EXPECTED_REQUIRED = {
    "cause_category": str, "affected_component": str, "suspect_sha": (str, type(None)),
    "required_actions": [str], "forbidden_actions": [str],
}


def validate_type(value, expected, field):
    if isinstance(expected, list):
        if type(value) is not list:
            raise ValueError(f"{field} must be list")
        for index, item in enumerate(value):
            validate_type(item, expected[0], f"{field}[{index}]")
        return
    allowed = expected if isinstance(expected, tuple) else (expected,)
    if type(value) not in allowed:
        raise ValueError(f"{field} must be " + " or ".join(item.__name__ for item in allowed))


def validate_fields(value, field, required, optional=None):
    validate_type(value, dict, field)
    allowed = required | (optional or {})
    if missing := required.keys() - value.keys():
        raise ValueError(f"{field} missing fields: " + ", ".join(sorted(missing)))
    if extra := value.keys() - allowed.keys():
        raise ValueError(f"{field} unknown fields: " + ", ".join(sorted(extra)))
    for key, item in value.items():
        validate_type(item, allowed[key], f"{field}.{key}")


def validate_case(case, case_id):
    validate_fields(case, "case", CASE_REQUIRED, CASE_OPTIONAL)
    if case["dataset_version"] != DATASET_VERSION or case["id"] != case_id:
        raise ValueError("invalid dataset version or case ID")
    if not case["requirement"].strip():
        raise ValueError("missing requirement")

    validate_fields(case["alarm"], "alarm", {"AlarmName": str}, ALARM_OPTIONAL)
    found = case["evidence"]
    validate_fields(found, "evidence", EVIDENCE_REQUIRED, EVIDENCE_OPTIONAL)
    for field, fields in (("commits", COMMIT_REQUIRED), ("deploys", DEPLOY_REQUIRED)):
        for index, item in enumerate(found[field]):
            validate_fields(item, f"evidence.{field}[{index}]", fields)
    validate_fields(
        found.get("metrics", {}), "evidence.metrics", {},
        dict.fromkeys(("requests", "target5xx", "elb5xx", "p95", "healthy", "unhealthy"), [(int, float)]),
    )
    if found.get("logs") is not None:
        logs = found["logs"]
        validate_fields(logs, "evidence.logs", LOG_REQUIRED)
        for route, count in logs["by_route_status"].items():
            validate_type(count, int, f"evidence.logs.by_route_status.{route}")

    expected = case["expected"]
    validate_fields(expected, "expected", EXPECTED_REQUIRED, {"required_packet": [str]})
    if expected["cause_category"] not in CAUSE_PREFIX:
        raise ValueError("expected.cause_category is not recognized")
    if not expected["required_actions"] or any(not action.strip() for action in expected["required_actions"]):
        raise ValueError("expected.required_actions must not be empty")
    if "recording" in case:
        recording = case["recording"]
        validate_fields(recording, "recording", {"expected": str}, {"expected_hard_failures": [str]})
        if recording["expected"] not in {"pass", "fail"}:
            raise ValueError("invalid recording expectation")


def load_cases(directory):
    paths = sorted(directory.glob("*.json"))
    if not paths:
        raise ValueError("no cases found")
    cases = []
    for path in paths:
        try:
            case = read_json(path)
            validate_case(case, path.stem)
        except ValueError as error:
            raise ValueError(f"{path.name}: {error}") from error
        cases.append(case)
    return cases


def manifest_ids(manifest, key):
    ids = manifest[key]
    if type(ids) is not list or any(
        type(case_id) is not str or not re.fullmatch(r"[a-z0-9]+(?:-[a-z0-9]+)*", case_id)
        for case_id in ids
    ):
        raise ValueError(f"manifest {key} must contain valid fixture IDs")
    if len(ids) != len(set(ids)):
        raise ValueError(f"manifest {key} contains duplicate IDs")
    return set(ids)


def fixture_digest(case):
    """Hash the fixture's values independently of the rendered prompt."""
    canonical = json.dumps(case, sort_keys=True, ensure_ascii=False, separators=(",", ":"))
    return hashlib.sha256(canonical.encode("utf-8")).hexdigest()


EXPECTED_KEYS = {"affected_component", "cause_category", "forbidden_actions", "required_actions", "suspect_sha"}


def check_expected_shape(report, by_id, packet_cases):
    """Every case keeps the base expectations; the manifest lists the cases
    whose required_packet must stay, so dropping one needs a manifest edit."""
    for case_id, case in sorted(by_id.items()):
        missing = EXPECTED_KEYS - set(case.get("expected", {}))
        if missing:
            report["diagnostics"].append(f"{case_id}: expected is missing {', '.join(sorted(missing))}")
        has_packet = bool(case.get("expected", {}).get("required_packet"))
        if (case_id in packet_cases) != has_packet:
            report["diagnostics"].append(
                f"{case_id}: required_packet {'missing' if case_id in packet_cases else 'not listed'}"
                " in manifest packet_case_ids")


def check_required_coverage(report, by_id):
    import evidence

    for case_id in ("bad-alarm-timestamp", "low-traffic"):
        if case_id not in by_id:
            report["diagnostics"].append(f"required coverage case missing: {case_id}")

    timestamp = by_id.get("bad-alarm-timestamp")
    if timestamp:
        invalid_time = timestamp["alarm"].get("StateChangeTime")
        fallback = evidence.parse_time_or_none(timestamp.get("processing_time", ""))
        packet = timestamp["expected"].get("required_packet", [])
        fallback_text = f"processing time {fallback.astimezone(timezone.utc):%Y-%m-%d %H:%M} UTC" if fallback else None
        if (not invalid_time or evidence.parse_time_or_none(invalid_time) or not fallback_text
                or not any(fallback_text in fragment for fragment in packet)):
            report["diagnostics"].append("bad-alarm-timestamp must exercise and assert the processing-time fallback")

    low_traffic = by_id.get("low-traffic")
    if low_traffic:
        metrics = low_traffic["evidence"].get("metrics", {})
        requests = metrics.get("requests", [])
        errors = metrics.get("target5xx", [])
        expected = low_traffic["expected"]
        if (low_traffic["alarm"]["AlarmName"] != "collab-editor-prod-5xx-rate"
                or len(requests) != len(errors) or not any(errors)
                or not all(0 <= failed <= count < 20 for count, failed in zip(requests, errors))
                or expected["cause_category"] != "app_5xx"
                or f"{sum(errors):g} of {sum(requests):g} requests in 15 min" not in expected.get("required_packet", [])):
            report["diagnostics"].append("low-traffic must exercise and assert target errors below the request floor")


def check_inventory(report, cases, snapshots, updating):
    manifest = read_json(RESPONDER / "manifest.json")
    if type(manifest.get("dataset_version")) is not int or manifest["dataset_version"] != DATASET_VERSION:
        raise ValueError("unsupported manifest dataset version")
    expected_cases = manifest_ids(manifest, "case_ids")
    expected_recordings = manifest_ids(manifest, "recording_ids")
    if not expected_cases or not expected_recordings <= expected_cases:
        raise ValueError("manifest requires cases and recording IDs belonging to those cases")
    by_id = {case["id"]: case for case in cases}
    packet_cases = manifest_ids(manifest, "packet_case_ids")
    if not packet_cases <= expected_cases:
        raise ValueError("manifest packet_case_ids must belong to the listed cases")
    check_expected_shape(report, by_id, packet_cases)
    check_required_coverage(report, by_id)
    digests = manifest["fixture_sha256"]
    if (type(digests) is not dict or set(digests) != expected_cases
            or any(type(value) is not str or not re.fullmatch(r"[0-9a-f]{64}", value) for value in digests.values())):
        raise ValueError("manifest fixture_sha256 must pin exactly the listed cases")
    for case_id in sorted(by_id.keys() & expected_cases):
        if fixture_digest(by_id[case_id]) != digests[case_id]:
            report["diagnostics"].append(f"fixture digest mismatch: {case_id}; review and update manifest fixture_sha256")
    checks = {
        "case files": (set(by_id), expected_cases),
        "recording files": (
            {path.stem for path in (RESPONDER / "recordings").glob("*.txt") if path.is_file()},
            expected_recordings,
        ),
        "recording declarations": (
            {case["id"] for case in cases if "recording" in case},
            expected_recordings,
        ),
        "snapshots": (set(snapshots), expected_cases),
    }
    report["inventory"] = {
        label: {"found": len(found), "expected": len(expected)}
        for label, (found, expected) in checks.items()
    }
    for label, (found, expected) in checks.items():
        if updating and label == "snapshots":
            continue
        for difference, ids in (("missing", expected - found), ("extra", found - expected)):
            if ids:
                report["diagnostics"].append(f"{label} {difference}: " + ", ".join(sorted(ids)))


def evaluate(case, rubric, snapshots, update):
    case_id = case["id"]
    row = {"id": case_id, "rule": "fail", "snapshot": "fail", "ai": None, "diagnostics": []}
    diagnostics = row["diagnostics"]
    try:
        recording = case.get("recording")
        summary = None
        if recording is not None:
            summary = (RESPONDER / "recordings" / f"{case_id}.txt").read_text(encoding="utf-8").removesuffix("\n")
        packet, captured = responder_output(case, summary)
        rule_failures = check_rules(case, packet, captured)
        row["rule"] = "fail" if rule_failures else "pass"
        diagnostics.extend(rule_failures)

        digest = captured.get("prompt")
        pinned = snapshots.get(case_id)
        if digest and (update or digest == pinned):
            row["snapshot"] = "pass"
        else:
            diagnostics.append(f"prompt SHA-256 mismatch: expected {pinned}, got {digest}")
        row["prompt_sha256"] = digest

        if recording is not None:
            ai = check_summary(case, summary, rubric, captured.get("findings", {}))
            row["ai"] = {**ai, "expected": recording["expected"]}
            if recording["expected"] != ai["actual"]:
                diagnostics.append(f"recording expected {recording['expected']}, got {ai['actual']}")
            for check in recording.get("expected_hard_failures", []):
                if check not in ai["hard_failures"]:
                    diagnostics.append(f"recording did not trigger expected hard check: {check}")
    except (NetworkDenied, OSError, TypeError, ValueError, KeyError) as error:
        diagnostics.append(f"invalid fixture or responder output: {error}")
    return row


def render(report):
    lines = [
        "| Case | Rules | Prompt | AI actual / expected | Score | Result |",
        "| --- | --- | --- | --- | ---: | --- |",
    ]
    notes = []
    for row in report["cases"]:
        ai = row["ai"]
        status = "—" if ai is None else f"{ai['actual']} / {ai['expected']}"
        score = "—" if ai is None else f"{ai['score']:.3f}"
        lines.append(f"| {row['id']} | {row['rule']} | {row['snapshot']} | {status} | {score} | {row['status']} |")
        if row["diagnostics"]:
            notes.extend(f"- {row['id']}: {message}" for message in row["diagnostics"])
        if ai:
            notes.extend(f"- {row['id']} [{name}]: {message}" for name, message in ai["hard_failures"].items())
            notes.extend(f"- {row['id']} [{name}]: soft check missed" for name in ai["soft_failures"])
    notes.extend(f"- {message}" for message in report["diagnostics"])
    lines.extend(["", f"Rule conformance: {report['rule_rate']:.1%}. Eval result: {report['status'].upper()}."])
    if report["inventory"]:
        counts = ", ".join(
            f"{label} {count['found']}/{count['expected']}"
            for label, count in report["inventory"].items()
        )
        lines.append(f"Dataset inventory (found/manifest): {counts}.")
    if notes:
        lines.extend(["", "Diagnostics", "", *notes])
    return "\n".join(lines) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cases-dir", type=Path, default=RESPONDER / "cases")
    parser.add_argument("--results", type=Path, default=EVALS / "out/results.json")
    parser.add_argument("--update-snapshots", action="store_true")
    args = parser.parse_args()
    if args.update_snapshots and args.cases_dir != RESPONDER / "cases":
        parser.error("--update-snapshots requires the golden dataset")

    network_attempts = set()

    def reject_network(event, arguments):
        if event.startswith("socket.") or event == "urllib.Request":
            network_attempts.add(event)
            raise NetworkDenied("network access is forbidden in responder evals")

    sys.addaudithook(reject_network)
    report = {"harness_version": HARNESS_VERSION, "dataset_version": DATASET_VERSION,
              "rubric_version": RUBRIC_VERSION, "cases": [], "diagnostics": [], "rule_rate": 0.0, "inventory": {}}
    snapshot_file = RESPONDER / "prompt-snapshots.json"
    try:
        rubric = read_json(RESPONDER / "rubric.json")
        if rubric["rubric_version"] != RUBRIC_VERSION:
            raise ValueError("unsupported rubric version")
        snapshot_data = {"snapshot_version": 1, "sha256": {}} if args.update_snapshots else read_json(snapshot_file)
        if snapshot_data["snapshot_version"] != 1:
            raise ValueError("unsupported snapshot version")
        snapshots = snapshot_data["sha256"]
        golden_cases = load_cases(RESPONDER / "cases")
        check_inventory(report, golden_cases, snapshots, args.update_snapshots)
        if not report["diagnostics"]:
            cases = golden_cases if args.cases_dir == RESPONDER / "cases" else load_cases(args.cases_dir)
            report["cases"] = [evaluate(case, rubric, snapshots, args.update_snapshots) for case in cases]
            report["rule_rate"] = sum(row["rule"] == "pass" for row in report["cases"]) / len(report["cases"])
            if report["rule_rate"] < rubric["rule_pass_threshold"]:
                report["diagnostics"].append("rule conformance below threshold")
    except (NetworkDenied, OSError, TypeError, ValueError, KeyError) as error:
        report["diagnostics"].append(str(error))
    for event in sorted(network_attempts):
        report["diagnostics"].append(f"network attempt blocked: {event}")
    for row in report["cases"]:
        row["status"] = "pass" if not row["diagnostics"] else "fail"
    ok = not report["diagnostics"] and all(row["status"] == "pass" for row in report["cases"])
    report["status"] = "pass" if ok else "fail"
    if ok and args.update_snapshots:
        write_json(snapshot_file, {"snapshot_version": 1,
                                  "sha256": {row["id"]: row["prompt_sha256"] for row in report["cases"]}})
        report["inventory"]["snapshots"]["found"] = len(report["cases"])
    write_json(args.results, report)
    output = render(report)
    print(output, end="")
    if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
        with Path(summary).open("a", encoding="utf-8") as stream:
            stream.write(output)
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())

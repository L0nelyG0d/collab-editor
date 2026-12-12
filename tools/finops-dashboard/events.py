"""Shared allowlisted metadata projection and local JSONL I/O."""

import argparse
import hashlib
import json
import re
from datetime import date, datetime, timezone
from pathlib import Path

from delivered import repository_issues

ROOT = Path(__file__).resolve().parent
MAX_JSONL_LINE_BYTES = 1024 * 1024
TOKEN_KINDS = ("input", "output", "cache_read", "cache_write", "input_unknown_cache")
INVALID = "invalid"
# Family patterns enumerate allowed suffixes instead of copying arbitrary model text.
VERSION = r"[0-9]{1,2}(?:\.[0-9]{1,2}){0,2}"
DATE_PART = r"20[0-9]{2}-[0-9]{2}-[0-9]{2}|20[0-9]{6}"
DATE = rf"(?P<snapshot>{DATE_PART})"
MODEL_FAMILIES = tuple(map(re.compile, (
    rf"claude-(?:opus|sonnet|haiku|fable|mythos)-{VERSION}(?:-[0-9]{{1,2}})?(?:-{DATE}|-latest)?",
    rf"claude-{VERSION}(?:-[0-9]{{1,2}})?-(?:opus|sonnet|haiku|fable|mythos)(?:-{DATE}|-latest)?",
    rf"gpt-{VERSION}(?:-(?:mini|nano|pro|turbo|sol|astra|terra|luna|codex(?:-spark|-max|-mini)?))?(?:-{DATE}|-latest)?",
    rf"o[134](?:-(?:mini|pro))?(?:-{DATE}|-latest)?",
    rf"gemini-{VERSION}-(?:flash(?:-lite)?|pro)(?:-(?:preview|latest|thinking|exp))?(?:-(?P<snapshot>{DATE_PART}|[0-9]{{2}}-[0-9]{{2}}))?",
    rf"codex-(?:mini|{VERSION})(?:-{DATE}|-latest)?",
)))
IDENTIFIER = re.compile(r"(?:[0-9a-fA-F]{12,64}|[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12})")
BRANCH = re.compile(r"issue-([1-9][0-9]{0,10})-[a-zA-Z0-9][a-zA-Z0-9._-]{0,95}")
OTHER_BRANCH = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9._/-]{0,127}")
SECRET_LIKE = re.compile(
    r"[0-9]{12,}|(?:^|[._-])(?:sk|pk|gh[pousr]|github[-_]pat|xox[baprs]|"
    r"bearer|secret|token|passwd|password|api[-_]key)(?:[._-]|$)"
    r"|(?:^|[._-])(?:akia|asia)[a-z0-9]{16}(?:[._-]|$)", re.IGNORECASE,
)
ROLES = {"engineer", "qa", "reviewer", "orchestrator", "pm", "architect", "default", "worker"}
FAILURES = {"timeout", "rate_limit", "overloaded", "cancelled", "api_error"}


def digest(*parts):
    return hashlib.sha256(json.dumps(parts, separators=(",", ":")).encode()).hexdigest()


def opaque(value):
    accepted = validated_text(value, IDENTIFIER)
    return digest(accepted) if accepted not in (None, INVALID) else accepted


def opaque_identity(value):
    return digest(value) if isinstance(value, str) and value else None


def validated_text(value, pattern):
    if value is None:
        return None
    if isinstance(value, str) and pattern.fullmatch(value) and not SECRET_LIKE.search(value):
        return value
    return INVALID


def valid_snapshot_date(snapshot):
    if snapshot is None:
        return True
    if len(snapshot) == 5:
        # A yearless month-day can occur in a leap year.
        snapshot = f"2000-{snapshot}"
    elif len(snapshot) == 8:
        snapshot = f"{snapshot[:4]}-{snapshot[4:6]}-{snapshot[6:]}"
    try:
        date.fromisoformat(snapshot)
    except ValueError:
        return False
    return True


def model_name(value):
    if value is None:
        return None
    if (isinstance(value, str) and len(value) <= 64
            and all(len(part) <= 12 for part in value.split("-"))):
        for pattern in MODEL_FAMILIES:
            match = pattern.fullmatch(value)
            if match and valid_snapshot_date(match["snapshot"]):
                return value
    return INVALID


def issue_number(value):
    branch = validated_text(value, OTHER_BRANCH)
    if branch in (None, INVALID):
        return branch
    if branch.startswith("issue-"):
        match = BRANCH.fullmatch(branch)
        return int(match[1]) if match else INVALID
    return None


def numeric_field(value):
    return INVALID if value is not None and count(value) is None else value


def mapping(value):
    return value if isinstance(value, dict) else {}


def count(value):
    return value if type(value) is int and value >= 0 else None


def timestamp(value):
    if isinstance(value, str):
        try:
            parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
            if parsed.tzinfo is not None:
                return parsed.astimezone(timezone.utc).isoformat().replace("+00:00", "Z")
        except (ValueError, OverflowError):
            pass
    return None


def choice(value, options):
    if value is None:
        return None
    return value if isinstance(value, str) and value in options else INVALID


def event(source, row, context, identity, usage):
    raw_time = row.get("timestamp")
    when = timestamp(raw_time)
    if when is None and raw_time is not None:
        when = INVALID
    session = opaque(context.get("sessionId"))
    fields = {
        "schema_version": 1,
        "event_id": digest(source, opaque_identity(context.get("sessionId")), identity),
        "source": source,
        "session_id": session,
        "parent_id": opaque(context.get("parentId")),
        "attempt_id": opaque(context.get("attemptId")),
        "timestamp": when,
        "agent_role": choice(context.get("agentRole"), ROLES),
        "provider": choice(context.get("provider"), {"anthropic", "openai", "azure", "bedrock", "vertex"}),
        "model": model_name(context.get("model")),
        "tokens": {kind: numeric_field(amount) for kind, amount in zip(TOKEN_KINDS, (*usage, None))},
        "issue": issue_number(context.get("gitBranch")),
        "retry_index": numeric_field(context.get("retryIndex")),
        "retry_reason": choice(context.get("retryReason"), FAILURES),
        "outcome": choice(context.get("outcome"), {"success", "failure", "cancelled"}),
        "failure_category": choice(context.get("failureCategory"), FAILURES),
    }
    fields["rejected_fields"] = sum(value == INVALID for value in fields.values())
    fields["rejected_fields"] += sum(value == INVALID for value in fields["tokens"].values())
    return fields


def rows(path, stats):
    try:
        with path.open("rb") as source:
            # Leave room for a CRLF terminator at the size limit.
            read_size = MAX_JSONL_LINE_BYTES + 2
            while line := source.readline(read_size):
                line_size = len(line)
                if line.endswith(b"\r\n"):
                    line_size -= 2
                elif line.endswith(b"\n"):
                    line_size -= 1
                if line_size > MAX_JSONL_LINE_BYTES:
                    stats["skipped_lines"] += 1
                    # Discard the remainder in bounded chunks before reading another record.
                    while line and not line.endswith(b"\n"):
                        line = source.readline(read_size)
                    continue
                try:
                    row = json.loads(line)
                except Exception:
                    stats["skipped_lines"] += 1
                    continue
                if not isinstance(row, dict):
                    stats["skipped_lines"] += 1
                    continue
                yield row
    except OSError:
        stats["unreadable_files"] += 1


def read_events(path):
    with path.open(encoding="utf-8") as handle:
        events = [json.loads(line) for line in handle if line.strip()]
    if any(count(item.get("rejected_fields")) is None
           or (item["model"] != INVALID and model_name(item["model"]) == INVALID)
           for item in events):
        raise ValueError("events file contains legacy metadata; regenerate it at a new output path")
    return events


def import_cli(source, importer, pattern):
    parser = argparse.ArgumentParser(description=f"Import {source} usage metadata")
    parser.add_argument("inputs", nargs="+", type=Path, help="JSONL files or directories")
    parser.add_argument("--output", type=Path, default=ROOT / "out/events.jsonl")
    parser.add_argument("--repository-issues", type=Path,
                        help="GitHub issue export (open and closed) for verifying shared-log attribution")
    args = parser.parse_args()
    repository_numbers = None
    if args.repository_issues is not None:
        try:
            raw_export = args.repository_issues.read_text(encoding="utf-8")
            if not raw_export.strip():
                raise ValueError("export is empty")
            export = json.loads(raw_export)
            if export == []:
                raise ValueError("export contains no pages")
            repository_numbers = {issue["number"] for issue in repository_issues(export)}
        except OSError:
            parser.exit(2, f"{parser.prog}: error: --repository-issues: cannot read export\n")
        except UnicodeError:
            parser.exit(2, f"{parser.prog}: error: --repository-issues: export must use UTF-8\n")
        except json.JSONDecodeError:
            parser.exit(2, f"{parser.prog}: error: --repository-issues: invalid JSON\n")
        except RecursionError:
            parser.exit(2, f"{parser.prog}: error: --repository-issues: JSON is nested too deeply\n")
        except ValueError as exc:
            parser.exit(2, f"{parser.prog}: error: --repository-issues: {exc}\n")
    paths = set()
    for path in args.inputs:
        paths.update(path.rglob(pattern) if path.is_dir() else [path])

    stats = {"skipped_lines": 0, "unreadable_files": 0, "duplicates": 0}
    events = {}
    for path in sorted(paths):
        for item in importer(rows(path, stats)):
            key = item["event_id"]
            existing = events.get(key)
            if existing is not None:
                stats["duplicates"] += 1
                # Claude snapshots can repeat a message while its output is growing.
                if (count(item["tokens"]["output"]) or 0) < (count(existing["tokens"]["output"]) or 0):
                    continue
            events[key] = item

    output = args.output
    output.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    previous = read_events(output) if output.exists() else []
    retained = [item for item in previous if item["source"] != source]
    combined = [*retained, *events.values()]
    if repository_numbers is not None:
        for item in combined:
            if type(item["issue"]) is int and item["issue"] not in repository_numbers:
                item["issue"] = INVALID
                item["rejected_fields"] += 1
    output.write_text("".join(json.dumps(item) + "\n" for item in combined), encoding="utf-8")
    stats_path = output.with_suffix(f".{source}.stats.json")
    stats_path.write_text(json.dumps(stats) + "\n", encoding="utf-8")
    print(f"{source}: {len(events)} events, {stats}")

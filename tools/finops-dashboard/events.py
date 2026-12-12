"""Shared allowlisted metadata projection and local JSONL I/O."""

import argparse
import hashlib
import json
import re
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent
TOKEN_KINDS = ("input", "output", "cache_read", "cache_write", "input_unknown_cache")
MODEL = re.compile(r"(?:claude-(?:sonnet|opus|haiku)-[0-9]+(?:-[0-9]+)*"
                   r"|claude-[0-9]+(?:-[0-9]+)*-(?:sonnet|opus|haiku)(?:-[0-9]{8})?"
                   r"|gpt-[0-9]+(?:\.[0-9]+)*(?:-(?:mini|nano|codex|sol|astra|terra|luna|pro))?(?:-[0-9]{4}-[0-9]{2}-[0-9]{2})?"
                   r"|o[134](?:-mini|-pro)?)")
ROLES = {"engineer", "qa", "reviewer", "orchestrator", "pm", "architect", "default", "worker"}
FAILURES = {"timeout", "rate_limit", "overloaded", "cancelled", "api_error"}


def digest(*parts):
    return hashlib.sha256(json.dumps(parts, separators=(",", ":")).encode()).hexdigest()


def opaque(value):
    return digest(value) if isinstance(value, str) and value else None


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
    return value if isinstance(value, str) and value in options else None


def event(source, row, context, identity, usage):
    branch = context.get("gitBranch")
    match = re.fullmatch(r"issue-([1-9][0-9]*)-.+", branch) if isinstance(branch, str) else None
    model = context.get("model")
    when = timestamp(row.get("timestamp"))
    session = opaque(context.get("sessionId"))
    return {
        "schema_version": 1,
        "event_id": digest(source, session, identity),
        "source": source,
        "session_id": session,
        "parent_id": opaque(context.get("parentId")),
        "attempt_id": opaque(context.get("attemptId")),
        "timestamp": when,
        "agent_role": choice(context.get("agentRole"), ROLES),
        "provider": choice(context.get("provider"), {"anthropic", "openai", "azure", "bedrock", "vertex"}),
        "model": model if isinstance(model, str) and MODEL.fullmatch(model) else None,
        "tokens": {kind: count(amount) for kind, amount in zip(TOKEN_KINDS, (*usage, None))},
        "issue": int(match[1]) if match else None,
        "retry_index": count(context.get("retryIndex")),
        "retry_reason": choice(context.get("retryReason"), FAILURES),
        "outcome": choice(context.get("outcome"), {"success", "failure", "cancelled"}),
        "failure_category": choice(context.get("failureCategory"), FAILURES),
    }


def rows(path, stats):
    try:
        with path.open("rb") as source:
            for line in source:
                try:
                    row = json.loads(line)
                    if not isinstance(row, dict):
                        raise ValueError("expected object")
                except (UnicodeError, ValueError):
                    stats["skipped_lines"] += 1
                    continue
                yield row
    except OSError:
        stats["unreadable_files"] += 1


def read_events(path):
    with path.open(encoding="utf-8") as handle:
        return [json.loads(line) for line in handle if line.strip()]


def import_cli(source, importer, pattern):
    parser = argparse.ArgumentParser(description=f"Import {source} usage metadata")
    parser.add_argument("inputs", nargs="+", type=Path, help="JSONL files or directories")
    parser.add_argument("--output", type=Path, default=ROOT / "out/events.jsonl")
    args = parser.parse_args()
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
                if (item["tokens"]["output"] or 0) < (existing["tokens"]["output"] or 0):
                    continue
            events[key] = item

    output = args.output
    output.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    previous = read_events(output) if output.exists() else []
    retained = [item for item in previous if item["source"] != source]
    output.write_text("".join(json.dumps(item) + "\n" for item in [*retained, *events.values()]), encoding="utf-8")
    stats_path = output.with_suffix(f".{source}.stats.json")
    stats_path.write_text(json.dumps(stats) + "\n", encoding="utf-8")
    print(f"{source}: {len(events)} events, {stats}")

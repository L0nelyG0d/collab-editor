"""Import Codex token_count events, using last-call rather than cumulative usage."""

from events import count, event, import_cli, mapping


def import_rows(rows):
    context = {}
    turn = {}
    cumulative = None
    sequence = 0
    for row in rows:
        payload = mapping(row.get("payload"))
        if row.get("type") == "session_meta":
            git = mapping(payload.get("git"))
            context = {
                **payload, "sessionId": payload.get("id"),
                "gitBranch": git.get("branch"), "provider": payload.get("model_provider"),
            }
            continue
        if row.get("type") == "turn_context":
            turn = {**payload, "attemptId": payload.get("attemptId", payload.get("turn_id"))}
            continue
        if row.get("type") != "event_msg" or payload.get("type") != "token_count":
            continue
        info = mapping(payload.get("info"))
        usage = mapping(info.get("last_token_usage"))
        if not usage:
            continue
        total = mapping(info.get("total_token_usage")) or None
        if total is not None and total == cumulative:
            continue
        cumulative = total
        sequence += 1
        raw_input = count(usage.get("input_tokens"))
        cache_read = count(usage.get("cached_input_tokens"))
        if raw_input is not None and cache_read is not None and cache_read > raw_input:
            cache_read = None
        uncached = None
        if raw_input is not None and cache_read is not None and cache_read <= raw_input:
            uncached = raw_input - cache_read
        identity = [row.get("timestamp"), total if total is not None else sequence]
        call_metadata = {key: payload[key] for key in (
            "retryIndex", "retryReason", "outcome", "failureCategory",
        ) if key in payload}
        yield event("codex", row, {**context, **turn, **call_metadata}, identity, (
            uncached, usage.get("output_tokens"), cache_read, usage.get("cache_write_tokens"),
            raw_input if uncached is None else None,
        ))


if __name__ == "__main__":
    import_cli("codex", import_rows, "rollout-*.jsonl")

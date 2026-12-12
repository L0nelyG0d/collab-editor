"""Import Claude Code assistant-message usage snapshots."""

from events import event, import_cli, mapping


def import_rows(rows):
    for row in rows:
        message = mapping(row.get("message"))
        usage = mapping(message.get("usage"))
        if row.get("type") != "assistant" or not usage:
            continue
        context = {**row, "model": message.get("model")}
        context["parentId"] = row.get("parentUuid")
        if row.get("isApiErrorMessage") is True:
            context["outcome"] = "failure"
        identity = message.get("id") or row.get("uuid") or [row.get("timestamp"), [usage.get(key) for key in (
            "input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens",
        )]]
        yield event("claude-code", row, context, identity, (
            usage.get("input_tokens"), usage.get("output_tokens"),
            usage.get("cache_read_input_tokens"), usage.get("cache_creation_input_tokens"),
        ))


if __name__ == "__main__":
    import_cli("claude-code", import_rows, "*.jsonl")

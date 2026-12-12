# FinOps event schema (version 1)

Each JSONL object represents one model call with observed usage. Unknown scalar
fields are JSON null. Present values that fail validation become the literal
string "invalid". Counts are nonnegative integers. No raw log records appear
in this format.

| Field | Value |
| --- | --- |
| schema_version | Integer 1 |
| event_id | SHA-256 of the source, hashed session ID and call identity |
| source | claude-code or codex |
| session_id, parent_id, attempt_id | SHA-256 of the corresponding opaque source identifier, where present |
| timestamp | UTC ISO 8601 timestamp |
| agent_role | Known role name from an allowlist |
| provider, model | Recognized provider and model ID, or null |
| tokens | input (uncached), output, cache_read, cache_write. input_unknown_cache preserves observed Codex input when the uncached split is unknown and is always unpriced |
| issue | Positive integer from a valid issue-N-slug branch, null on other valid branches |
| rejected_fields | Count of fields replaced by "invalid", including token fields |
| retry_index, retry_reason | Zero-based index and allowlisted category where explicitly available |
| outcome, failure_category | Explicit success, failure or cancellation and allowlisted category when available |

Claude uses the assistant message ID, or record ID when missing. Without either,
the timestamp and usage are a weaker identity. Repeated assistant snapshots
keep the record with the largest observed output count. Provider is null when the source does not explicitly report it. Codex uses the session,
event timestamp and cumulative counters as an identity when available. It
counts last-call usage once and ignores repeated cumulative snapshots. Without
cumulative counters, the importer uses the event sequence within that file.
Raw paths and branch slugs are excluded. No attempt is inferred from a message
or error string.

Models must match one of the explicit lowercase ASCII family patterns in
events.py. Model IDs are at most 64 characters. Each dash-separated segment
is at most 12 characters and must match a family-specific word, version or
date. Unknown values become "invalid", and their usage remains unpriced.
Opaque output IDs must be bounded
hex or UUID strings before hashing. The raw identifiers used to derive an
event deduplication hash never leave the importer. Role, provider, retry
reason, outcome and failure category use fixed enums.

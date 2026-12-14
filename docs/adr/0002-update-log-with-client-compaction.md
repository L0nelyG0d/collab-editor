# ADR-0002: Update log with client-made compaction

- Status: accepted
- Date: 2026-12
- Issues: #13, #31, #37

## Context
Each acknowledged update is one row. Opening a document replays the snapshot and every row after it, so a busy document becomes slow to open and large to store. The server cannot merge Yjs updates itself ([ADR-0001](0001-yjs-crdt-with-opaque-server-log.md)).

## Decision
When more than 200 rows follow the snapshot, the server asks one connected writer for its full state at a given `seq` (`COMPACT_REQUEST`). It accepts `COMPACT` only for that `seq` from that connection, then replaces the snapshot and deletes the covered rows in one transaction. If another pod wrote rows meanwhile (two pods overlap during a deploy), the room resyncs instead of losing them (#31, #37).

## Consequences
- Open time and storage stay bounded without Yjs on the server.
- Compaction trusts the writer's state (accepted risk, [ADR-0005](0005-trusted-editors.md)).
- Compaction must be safe against races with other pods; tests cover the overlap.

## Alternatives considered
- **Never compact**: unbounded growth.
- **Decode and merge on the server** (a Yjs port or a Node sidecar): more runtime and code to keep in step with the clients.

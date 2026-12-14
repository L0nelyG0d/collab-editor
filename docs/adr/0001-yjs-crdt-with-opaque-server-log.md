# ADR-0001: Yjs CRDT in the clients, opaque update log on the server

- Status: accepted
- Date: 2026-12 (built in #6, #7)
- Issues: #6, #7, #12

## Context
Several people edit one document at once and keep editing offline. Edits made at the same time must merge without a lock and without losing either side, including edits that arrive hours later from an offline device.

## Decision
The document is a Yjs CRDT (`Y.Doc`) bound to TipTap in each browser. The Go server does not decode Yjs: it stores every update as an opaque row in `doc_updates`, acknowledges it after the commit and relays it to the other clients over a small binary WebSocket protocol (`_docs/plan.md`, Sync protocol). After connecting, a client sends whatever the server lacks, which is how offline edits arrive. Cursors travel as y-protocols awareness and are never stored.

## Consequences
- Merging is the clients' job; the server stays simple and fast and needs no Yjs code.
- The server cannot validate content, so a malicious editor can store a broken update ([ADR-0005](0005-trusted-editors.md)).
- The log grows with every keystroke batch, which needs compaction ([ADR-0002](0002-update-log-with-client-compaction.md)) and client coalescing (#181).

## Alternatives considered
- **Operational transformation with a central server**: needs a server-side transform for every operation type and does not handle long offline sessions well.
- **y-websocket or Hocuspocus server in Node**: a second runtime next to Go and its own persistence model; the course stack and team skills are Go.
- **Last-write-wins saves of the whole document**: loses concurrent edits.

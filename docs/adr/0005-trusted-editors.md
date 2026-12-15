# ADR-0005: Editors are trusted with document content

- Status: accepted
- Date: 2026-12
- Issues: #46, #101

## Context
The server relays Yjs updates and awareness without decoding them ([ADR-0001](0001-yjs-crdt-with-opaque-server-log.md)). A member with the editor role can therefore forge cursor names or comment authors, or store a malformed update or compaction that breaks the document.

## Decision
Accept this risk: editing rights mean trust, as in other shared editors. Viewers cannot write (UPDATE or COMPACT from a viewer closes the socket with 4403). Owners grant editing only to trusted people, and version history with restore is the recovery path. The rule is stated in `_docs/plan.md` (Rules).

## Consequences
- No Yjs validation on the server; the design stays simple.
- Abuse by an editor is recoverable from versions but not prevented.
- Revisit if the product opens editing to untrusted people (public links with the editor role).

## Alternatives considered
- **Server-side Yjs validation**: decoding every update in Go, and the schema rules would have to mirror TipTap's.
- **Signed authorship per update**: client keys and verification; large change for the current threat model.

# Specifications

Versioned specs of collab-editor. They describe what is built and merged on `main`; plans live in GitHub issues, product research in `docs/product/`.

| File | What it answers |
|---|---|
| [PRD.md](PRD.md) | What the product is, for whom, what is in and out of scope |
| [ARCHITECTURE.md](ARCHITECTURE.md) | How the system is built, deployed, secured and observed |
| [DATA_MODEL.md](DATA_MODEL.md) | Tables, relations, invariants and retention |
| [openapi.yaml](openapi.yaml) | The REST contract (a link to [`_docs/openapi.yaml`](../../_docs/openapi.yaml)) |
| [`../adr/`](../adr/) | Architecture Decision Records: why the main choices were made |

## Sources of truth

These specs summarise; when a detail differs, the file below wins and the spec is fixed in the same pull request.

| Topic | Source of truth | Enforced by |
|---|---|---|
| REST endpoints and errors | `_docs/plan.md` (REST API) and `_docs/openapi.yaml` | `TestOpenAPIMatchesPlan`, Redocly lint, generated frontend types (Contract workflow) |
| Sync protocol | `_docs/plan.md` (Sync protocol) | protocol tests on both sides: `backend/sync_test.go`, `frontend/src/collab/protocol.test.ts` |
| Tables | `backend/db/schema.sql`, listed in `_docs/plan.md` | `TestSchemaMatchesPlan`, the schema-gate tests |
| Files and modules | `_docs/architecture-map.md` | review |
| Visual design | `_docs/DESIGN.md` | review |

## Versioning

Each spec carries a version and the date it was last checked against `main`. A pull request that changes behaviour updates the affected spec, raises its minor version and names the issue in the change log at the end of the file. A change of scope or a new architectural decision raises the major version and adds an ADR.

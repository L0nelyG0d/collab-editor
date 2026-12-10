# Agent instructions

Read these before starting work. This file exists so Codex and other agents that look for a root `AGENTS.md` find the project rules.

- `_docs/AGENTS.md` - commands, rules, git workflow, document index
- `_docs/process.md` - roles, task lifecycle and the Simple/Normal/Hard rating of issues. Read before starting or closing any task
- `_docs/problems.md` - known problems and who works on them. Read it before starting; follow the mandatory Handoff Protocol in `_docs/process.md` before your limit or the end of the session
- `_docs/rules.md` - deployment, CI/CD and infrastructure rules (AWS, region `ap-southeast-2`, Free Plan only). Mandatory for any deploy, infra or ops task
- `_docs/team/devops.md` - the DevOps role

## Codex: model per issue rating

`_docs/process.md` rates each issue Simple / Normal / Hard and names Claude models. Codex uses the same rating with its own models (names change; pick from `/model`):

- Simple (docs, config values, small edits): smallest `codex-mini` model, reasoning effort `low`
- Normal (a typical feature, chart, workflow or module): default `codex` model, effort `medium`
- Hard (crosses layers, security, auth, IAM, concurrency, migrations, unknown-cause bugs): strongest `codex` model, effort `high`

State the rating and model at the start of each issue; if the session runs a different model, ask the user to switch. After two failed attempts at the same step, move up one level.

Token economy: read only the documents and files the issue needs, search with `rg`, read files in ranges, never open lock files, `node_modules/`, `dist/`, `.terraform/`, state files or `.env`, and trim command output. Never skip required verification to save tokens.

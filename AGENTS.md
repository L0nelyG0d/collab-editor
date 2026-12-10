# Agent instructions

Read these before starting work. This file exists so Codex and other agents that look for a root `AGENTS.md` find the project rules.

- `_docs/AGENTS.md` - commands, rules, git workflow, document index
- `_docs/process.md` - roles, task lifecycle and the Simple/Normal/Hard rating of issues. Read before starting or closing any task
- `_docs/problems.md` - known problems and who works on them. Read it before starting; follow the mandatory Handoff Protocol in `_docs/process.md` before your limit or the end of the session
- `_docs/rules.md` - deployment, CI/CD and infrastructure rules (AWS, region `ap-southeast-2`, Free Plan only). Mandatory for any deploy, infra or ops task
- `_docs/team/devops.md` - the DevOps role

## Codex: model per issue rating

`_docs/process.md` rates each issue Simple / Normal / Hard and names Claude models. For Codex, use this cost-saving policy:

- Simple (docs, config values, small edits): smallest available Codex/Luna model, reasoning effort `low`
- Normal (a typical feature, chart, workflow or module): standard Codex/Sol model, reasoning effort `low`
- Hard (crosses layers, security, auth, IAM, concurrency, migrations, unknown-cause bugs): standard Codex/Sol model, reasoning effort `medium`
- Astra, the strongest model, or `high` reasoning requires explicit user approval.
- Use at most one subagent at a time. More than one requires explicit user approval.

State the rating and model at the start of each issue. If the session runs a different model, state that accurately; do not ask the user to switch automatically. After two failed attempts at the same step, stop and ask the user before changing models or reasoning effort.

Token economy: read only the documents and files the issue needs, search with `rg`, read files in ranges, never open lock files, `node_modules/`, `dist/`, `.terraform/`, state files or `.env`, and trim command output. Never skip required verification to save tokens.

Commands

- `<install dependencies>`
- `<run the whole test suite>`
- `<run one test or package>`
- `<run the app locally>`

Rules

- Dependencies are tracked in `<manifest files>`
- Pre-approved packages: <list>. Everything else needs the user's approval
- Never commit tokens, passwords, or connection strings, and never paste a secret into a doc, an issue, or a commit message. Keep secrets in environment variables or a git-ignored `.env`
- For design questions, consult the user before changing anything: give several options and show how they would look

Git

- One branch per issue: `issue-<N>-<short-slug>`, created from an up-to-date `main`. The engineer commits only on that branch; QA checks that same branch; the code reviewer reviews it after QA PASS and is the only role that merges it into `main` (see `_docs/process.md`). Nobody commits to `main` directly except the code reviewer's merges and doc-only housekeeping
- Small, regular commits that each leave the tests passing
- Short imperative messages that reference the issue (`Refs #4`); `Closes #4` on the last commit of the issue
- Only the code reviewer pushes, and only `main` right after merging an approved issue (delete this delegation if you want to approve every push). No other role pushes; never force-push

Documents - look these up when relevant, don't load them all up front

- `_docs/process.md` - how work is organized: roles and the task lifecycle. Read before starting or closing any task
- `_docs/plan.md` - what the app does: features, endpoints, tables, rules
- `_docs/tasks.md` - the backlog, one task per GitHub issue
- `_docs/testing-guidelines.md` - read before writing tests
- `<design doc>` - read before anything touching the UI

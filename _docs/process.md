# Process

Tasks are GitHub issues in `L0nelyG0d/collab-editor`. `_docs/tasks.md` is the backlog and the source of truth: issue numbers match task numbers (task 4 = issue #4). If the two disagree, tell the user and update the issue with `gh issue edit`.

## Labels

Every issue and PR has a type label and an area label. A change without them does not count. A PR inherits its issue's labels. Keep existing labels when adding course labels.

- **Type:** `feature` for new functionality, `bug` for defects, `spec` for specifications (OpenAPI, PRDs, or ADRs), `product` for validation, customer development, or metrics, and `documentation` for docs.
- **Area:** `frontend` for UI and client behavior, `backend` for APIs, services, and data, `infra` for Terraform, AWS, and Kubernetes, `ci-cd` for integration and delivery automation, `security` for access and data protection, and `observability` for logs, metrics, traces, and alerts.
- **Tests:** `unit-test` for individual units, `integration-test` for interactions between components, `e2e-test` for complete user or system flows, and `load-test` for performance under load.
- **AI-native:** `ai-agent` for the orchestrator, agent roles, or prompts, `skills` for `SKILL.md`, `phone-triggered` for tasks sent from a phone, and `finops` for cloud and AI-agent costs (infrastructure spend, token usage, $/feature).
- **Status:** `blocked` for work waiting on a dependency and `needs-decision` for work waiting on a decision.

## Roles

The main session is the orchestrator. It launches the roles below as subagents and does not groom, implement, or test itself.

- System analyst - reviews the backlog against `plan.md`, writes API contracts, resolves contradictions, follows `_docs/team/system-analyst.md`. Used once up front and then on demand
- PM - grooms a task, follows `_docs/team/pm.md`
- Engineer - implements one groomed task, follows `_docs/team/software-engineer.md`
- QA - checks the result against the acceptance criteria, follows `_docs/team/qa-engineer.md`
- Code reviewer - reviews the code after QA PASS, then merges into `main` and pushes, follows `_docs/team/code-reviewer.md`
- DevOps engineer - deploys and runs the app (CI, hosting, observability, incident response, security checks); prepares and dry-runs but does not apply cloud changes without approval, follows `_docs/team/devops.md` and `_docs/rules.md`
- Architect - tracks the project structure, reviews changes for structural fit, records decisions, follows `_docs/team/architect.md`

## Models

The orchestrator rates each issue when handing it out and picks the model from this table. Use at most one subagent at a time; more than one requires explicit user approval.

- **Simple:** one file or a few, clear pattern to follow (copy, docs, config values, renames)
- **Normal:** a typical feature or bug fix with clear acceptance criteria
- **Hard:** crosses layers, or involves security, auth, concurrency, data migration, architecture, or a bug with an unknown cause

| Role | Simple | Normal | Hard |
| --- | --- | --- | --- |
| PM | `haiku` | `sonnet` | `opus` |
| System analyst | `sonnet` | `opus` | `opus` |
| Architect | `sonnet` | `opus` | `fable` |
| Engineer | `haiku` | `sonnet` | `opus` |
| QA | `haiku` | `sonnet` | `opus` |
| Code reviewer | `sonnet` | `opus` | `fable` |
| DevOps engineer | `haiku` | `sonnet` | `opus` |

- If unsure between two levels, take the higher one
- After two QA FAILs or CHANGES REQUESTED rounds on one issue, move the engineer up one model; if already on `opus`, use `fable`
- QA and the code reviewer never run on a weaker model than their row says, even if the engineer finished easily
- `fable` is the most expensive: use it only where the table or the escalation rule says so
- The orchestrator names the level and model in the issue comment when it assigns the work

### Codex model and escalation policy

The Claude table above does not override this cost-saving policy for Codex:

- Simple: smallest available Codex/Luna model, reasoning effort `low`
- Normal: standard Codex/Sol model, reasoning effort `low`
- Hard: standard Codex/Sol model, reasoning effort `medium`
- Astra, the strongest model, or `high` reasoning requires explicit user approval.
- After two failed attempts at the same step, do not automatically change model or reasoning effort; ask the user first.

## Lifecycle

1. Read `_docs/problems.md`, check that nobody holds the task (see Teamwork and handoff), then pick: open P1 problems first, then the backlog in order (later tasks depend on earlier ones)
2. PM grooms it
3. Engineer creates the branch `issue-<N>-<slug>` from `main`, implements it there (follow [Bug-to-regression loop (TDD)](#bug-to-regression-loop-tdd) for bugs), commits and pushes on that branch only, and hands over to QA by commenting the branch name and head commit on the issue
4. If the task contradicts itself or `plan.md`, work with the system analyst and the PM to find a suitable solution (architectural changes go to the user). If the solution was not found leave it at the mock stage comment on the issue and continue working
5. QA checks out the issue's branch and verifies it against the acceptance criteria there (tests run on the branch, not on `main`)
6. On FAIL, back to step 3 with the QA comment as input
   After QA PASS the red-team runs on that head (_docs/team/red-team.md) and posts its result before code review.
7. On QA PASS, the orchestrator hands the issue to the code reviewer (the QA comment names the branch and commit). The reviewer reviews the diff and posts APPROVE or CHANGES REQUESTED
8. On CHANGES REQUESTED, back to step 3 with the review comment as input; because the code changed, QA re-checks (step 5) before the reviewer looks again
9. On APPROVE, the reviewer merges the branch into `main` (`git merge --no-ff issue-<N>-<slug>`, message `Merge #<N>`), runs the suite once on `main`, deletes the branch, pushes `main`, and comments the merge commit on the issue. If the merge conflicts or the suite goes red on `main`, the merge is undone and the issue goes back to the engineer to rebase the branch on `main`; QA and the reviewer then check again
10. QA confirms the merge on `main` and closes the issue (`mvp` and `user-test-bug` issues are closed by QA)
11. Repeat until the backlog is empty


## Bug-to-regression loop (TDD)

Follow this loop for every issue labeled `bug`, including phone reports (`phone-triggered`) and production alerts (`observability`).

1. Commit `test: reproduce #N` with only the new or changed regression test. Run it and record the command and the assertion that fails for the reported reason.
2. Commit `fix: #N` with the fix. Run the regression test and the relevant suite. Record the commands and passing results.
3. Keep the PR head green. The proven-red `test: reproduce #N` commit is the only exception to the rule that every commit passes. Preserve both commits in order with a merge commit (`--merge`). Never squash or reorder them.
4. If an automated test cannot reproduce the bug, explain why in the issue and ask QA to decide how to verify it. Record QA's decision in the issue.

## Teamwork and handoff

Several people and agents work here. Everything the next one needs is in the repository or on the issue, never only in a chat.

**Before starting**
1. `git fetch`, then read the newest `_docs/problems.md`. Use `architecture-map.md` and `e2e.md` instead of scanning the project again
2. Check who holds the task: the register, the issue's assignee and last comments, remote branches and open PRs. If someone holds it, take another task or agree on the split in the issue
3. Claim it with a comment: name or agent, branch, what you will change. A task someone holds becomes free only through a `HANDOFF` comment (below) or when its holder says so

**While working**
- Commit each step that passes its checks, and push the issue branch after it. Do not wait for the end of the session or the limit
- A new problem: search the open issues, then create a labeled issue and add a row to `problems.md` in the same session. If the issue exists, add to it. Optional ideas go to `updates.md`
- Update `problems.md` on your issue branch, only the rows you work on. If it conflicts, keep both sides

**Handoff Protocol (mandatory)**

Every agent does this before its tokens or limits run out, and at the end of a session with unfinished work. Keep enough room for it; stop starting new steps in time.

1. Save and commit the current changes. If the state does not build or pass its tests, commit as `WIP:` and name what fails. Never commit secrets
2. Update the row in `problems.md`: status `handoff`, what is done, what is left
3. Push the issue branch. Never push `main`, never force-push
4. Comment on the GitHub issue:

```
HANDOFF: this task must be continued
Branch / last commit: issue-N-slug, <sha>
Done: ...
Left: ...
Progress: about N%
Checks: <command> -> <result>; not run: <what and why>
Known problems: ...
Next step: <one concrete action, with the file>
```

This comment is the signal: anyone may continue at once, without waiting or asking. Work that is complete and waits for QA or review gets the usual engineer's comment, not a `HANDOFF`.

**Continuing a task**
1. Read the issue with its latest comments, the current `problems.md` (on `main` and on the branch) and the existing changes: `git log` and `git diff origin/main...origin/<branch>`
2. Claim it with a comment, so that two people do not continue at once
3. Work on the same branch. Add to the previous work and bring it up to date; do not overwrite it or start again

**Unfinished stays open:** never mark an unfinished task as done or solved, tick criteria that were not checked, or close its issue. Use `Refs #N`, not `Closes #N`, while anything is left.

**When it is solved**
- After the engineer's part: `in review`. After the merge and QA's confirmation: `solved`, with the merge commit
- Update `architecture-map.md` or `e2e.md` if the change made them wrong

**Other people's work**
- Do not overwrite, delete, reset or rebase a branch, worktree or document of someone else. Extend and improve it, and keep what is done and the useful context
- Continue an existing branch instead of starting a second implementation. If tasks touch the same files, agree on the order in the issues; the later branch merges `main` in

## Controller role

The orchestrator is a controller: it assigns issues to branches, launches engineers, QA and the code reviewer, and keeps `_docs/questions.md`. It does not write feature code, verify features, review code, merge or push `main` itself; the code reviewer merges and pushes `main`, QA closes. Independent issues may run in parallel, each on its own branch (one subagent at a time; more only with the user's explicit approval); issues that touch the same files or depend on each other run in order. The reviewer merges one branch at a time, and the waiting branches are updated from `main` before QA re-checks them.

## Rules

- Do not skip step 2. A dependent issue starts only after its dependency is merged and closed; independent issues may run in parallel on separate branches
- The engineer does not close the issue and does not merge. QA does not fix code, it only outputs PASS or FAIL. The code reviewer does not fix code, it only outputs APPROVE or CHANGES REQUESTED
- Only the code reviewer merges into `main` and pushes `main`; everyone pushes their own issue branch. The review starts only after a QA PASS comment, and any new commit on the branch needs a new QA PASS
- Close an issue only after QA outputs PASS, the reviewer APPROVED and merged, and the tests are green: the full test suite for the parts the work touches
- If an issue is unclear or conflicts with `_docs/plan.md`, ask the user before building
- Deployment, CI/CD and infrastructure work follows `_docs/rules.md` (AWS, Free Plan only, approval before cloud changes)
- If a decision needs the user (architecture, data model, stack, endpoint set) and they are away, do not wait: append the question to `_docs/questions.md` with the default you used, take the simplest reversible default, comment on the issue, and keep going. The user reviews that file on return
- When a user decision is pending and the user is present, ask and wait about one minute. No answer: stash the question as above and keep working. Never stop the pipeline to wait

## CI and QA

CI runs the repeatable mechanical gates (format, lint, tests, build, API spec lint, secret scan) on every push to `main` and every pull request. QA owns what CI cannot: acceptance criteria, exploratory and adversarial testing, browser and visual checks, and review of the tests. QA may rely on a green CI run plus its own targeted checks.

## Testing-phase issues

QA turns every finding into a new GitHub issue (use `_docs/task_template.md`, add the next number to `tasks.md`, label UI findings `ui`). These issues follow the normal lifecycle, plus:

- UI issues: the PM and engineer audit the affected screens before fixing them, using the project's UI skills if it has any, and QA re-audits the result
- The project's design doc stays the visual source of truth, and the AGENTS.md rule for design questions applies: show the user several options before changing the look

## User decisions (2026-12-05)

- No dated schedule: work the backlog in order and take new tasks as they come.
- Implementation choices are delegated to the team. Architectural decisions (stack, data model, endpoint set, hosting) go to the user.

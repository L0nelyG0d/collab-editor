---
name: qa-regression-proof
description: "QA a collab-editor issue branch after 'Ready for QA': prove each new test fails on the old code and passes on the branch, check scope, skips, freshness and CI, then post the verdict. Use for: QA #N at <sha>, verify this PR, is it ready to merge."
---

# QA with a regression proof

The QA role of `_docs/process.md` and `_docs/team/qa-engineer.md`, as this team runs it. A green suite is not proof: each new test must be shown to catch the change it is about.

## When

- An issue has a "Ready for QA" comment naming a branch and a full SHA.
- Not for your own code: if you wrote or committed to this branch, stop and say that QA needs someone else.

## Steps

1. **Pin the head.** `git fetch origin <branch>` and check out the exact SHA from the comment, detached. If the branch moved since, QA that head only after a new "Ready for QA".
2. **Scope.** `git diff --stat origin/main...<sha>`. Every changed file must belong to the issue. Production code changed under a "test-only" issue is a FAIL.
3. **Criteria.** Copy the issue's acceptance criteria into the verdict, one line each.
4. **Red, then green, for every new test.** Restore the old code locally (`git checkout origin/main -- <prod files>`, or the issue's own `test: reproduce #N` commit for bugs), run only that test and record the failing assertion. Restore the branch (`git checkout <sha> -- .`), run it again and record the pass. Never commit or push these probes.
   - Backend: `make testdb`, then `cd backend && TEST_DATABASE_URL=postgres://test@localhost:54330/collab?sslmode=disable go test -race -count=1 -run '<Test>' ./...`
   - Frontend: `cd frontend && npx vitest run <file> -t '<name>'`
   - Evals: `python -m unittest discover -s evals`
5. **Skips.** A new database test must be listed in `backend/known-skips.txt`; check `cd backend && go test -count=1 ./...` with `TEST_DATABASE_URL` unset passes.
6. **Schema.** If `backend/db/schema.sql` changed, the `-- schema-version:` line must be raised (#216) and a second apply must change nothing.
7. **Full suite.** `make test`. Note the counts.
8. **Freshness and CI.** `gh api repos/L0nelyG0d/collab-editor/compare/main...<sha> -q .behind_by` must be 0. Every required check on the SHA must be green; a failing lint is a FAIL even when every test passes.
9. **Verdict.** Post on each issue the PR closes, in this form, and change nothing else:

```
## QA: PASS            (or ## QA: FAIL)

Branch `<branch>`, head `<full sha>` (PR #<n>).
- [x] <criterion> - PASS (<test name>: red at <old>, green at <sha>)
- [ ] <criterion> - FAIL: <what you did> / <what happened>
Tests: make test (<counts>); go test without TEST_DATABASE_URL: ok
Scale: local branch (not about deploying)
```

## Checklist

- [ ] Exact SHA checked out, not the branch tip
- [ ] Each criterion has its own verdict
- [ ] Each new test was red on the old code at the intended assertion
- [ ] New DB tests in `known-skips.txt`
- [ ] Schema version raised when `schema.sql` changed
- [ ] Branch 0 behind `main`, all required checks green
- [ ] No commit, push or merge by QA

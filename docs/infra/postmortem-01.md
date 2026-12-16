# Postmortem 01: a two-day-old deploy run was approved and rolled production back

- **Status:** final. Blameless: this document is about the system, not about who clicked what.
- **Date of the incident:** 2026-12-14 (UTC); 2026-12-15 just after midnight in Almaty (UTC+5), which is why some issue comments say "2026-12-15".
- **Issue:** #281 (fix: PR #288, merge commit `83c4808`). Follow-ups: #290, #291.
- **Written:** 2026-12-16, for #344 (course §3.6), from the GitHub record only (see [Sources](#sources)). Where the record does not say something, this document says "unknown" and names where it was looked for.

## Summary

The Deploy workflow (`.github/workflows/deploy.yml`) had one workflow-level concurrency group, `deploy`, with `cancel-in-progress: false`. A run for commit `c2d3e87` reached the `production` approval gate on 2026-12-12 and was never approved or cancelled, so it held the group for two days. Every later Deploy run queued behind it and was replaced by the next one: 46 runs were cancelled without deploying anything. On 2026-12-14 at 19:41 UTC that old run was approved. It rolled `collab-prod` back to the 2026-12-12 image. A manual Deploy run of the current `main` head (`41510e3`) put the current code back 5 minutes 24 seconds later. No data was lost: the old schema file is additive only.

## Impact

- **Production ran a 2-day-old version for 5 minutes 24 seconds:** the old image was rolled out between 19:41:19 and 19:41:44 UTC, and the current image between 19:46:19 and 19:46:43 UTC (job steps of runs 48970471791 and 49375005627). `c2d3e87` was 255 commits behind `41510e3` (GitHub compare API).
- **Production got no new code for two days:** 46 Deploy runs created between 2026-12-12 12:10 UTC and 2026-12-14 18:39 UTC ended `cancelled`. The longest one waited 34.3 hours (run 49013286200, from 2026-12-12 18:59 to 2026-12-14 05:19 UTC).
- **Data:** no schema object was downgraded. The 2026-12-12 `schema.sql` uses `IF NOT EXISTS` only (#281 issue body).
- **Users:** unknown. There is no record of user reports, error rates or failed requests for 19:41 to 19:47 UTC. Looked in: #281 and its comments, PR #288, `_docs/problems.md`, `_docs/alerts.md`. CloudWatch and Grafana data were not read for this document (no AWS access in the writing session); see [Open questions](#open-questions).

## Timeline (UTC)

All times come from the GitHub Actions API (run and job step timestamps) unless another source is named.

| Time | Event | Source |
|---|---|---|
| 2026-12-12 11:46 | `c2d3e87` (merge of PR #131) lands on `main` | commit API |
| 2026-12-12 11:47 | Deploy run 48970471791 for `c2d3e87` starts; `build` and `deploy-dev` succeed by 11:48:57, then `deploy-prod` waits for the `production` approval | run 48970471791, jobs |
| 2026-12-12 12:10 to 2026-12-14 19:38 | 46 later Deploy runs end `cancelled`. With one workflow-level group, a newer queued run replaces the one that was pending, and the waiting run is never replaced | Deploy workflow runs list; #281 issue body |
| 2026-12-14 18:37 | `41510e3` (merge of PR #280) lands on `main` | commit API |
| 2026-12-14 18:39 to 19:38 | Its automatic Deploy run 49362837596 sits pending with no jobs and is cancelled at 19:38:15 | run 49362837596 |
| 2026-12-14 19:38:26 | Deploy run 49375005627 for `41510e3` is started by hand (`workflow_dispatch`); it also waits behind the group | run 49375005627 |
| 2026-12-14 19:41:13 | The 2-day-old run 48970471791 is approved for `production`; `deploy-prod` starts | run 48970471791 jobs; approvals API |
| 2026-12-14 19:41:19 to 19:41:44 | "Deploy to collab-prod" succeeds: **prod now runs `c2d3e87`** | run 48970471791, step 6 |
| 2026-12-14 19:41:44 | "Smoke test production" fails; the old run's `PROD_URL` now answered 301 | step 7; #281 issue body |
| 2026-12-14 19:41:49 | Run 48970471791 ends `failure`, releasing the group | run 48970471791 |
| 2026-12-14 19:41:51 | Run 49375005627 starts `build` | run 49375005627 jobs |
| 2026-12-14 19:46:13 | Run 49375005627 `deploy-prod` starts after its approval | run 49375005627 jobs |
| 2026-12-14 19:46:19 to 19:46:43 | "Deploy to collab-prod" succeeds: **prod runs `41510e3` again**; smoke test passes at 19:46:45 | run 49375005627, steps 6 and 7 |
| 2026-12-14 19:48 | #281 opened | issue API |
| 2026-12-14 20:10 to 20:25 | Fix on `issue-281-stale-deploy` (PR #288): red test `98cfefe`, fix `7defcb9`, QA FAIL, fix `f90ecd3`, QA PASS, red-team (2 low findings: #290, #291), review APPROVE, merge `83c4808` at 20:25:42 | #281 comments; commit API |
| 2026-12-14 20:27 to 20:33 | Deploy run 49384934906 for `83c4808` is approved after `main` moved to `8e86708`; `deploy-prod` refuses it at "Refuse a stale run (not the head of main)", before AWS credentials | run 49384934906; #281 comment 20:36 |
| 2026-12-14 20:33 to 20:37 | Deploy run 49386237671 for `8e86708` succeeds in all jobs; QA confirms live | run 49386237671; #281 comment 20:45 |
| 2026-12-15 10:47 | #290 and #291 closed (the `supersede` selection now has a test, `scripts/test-supersede.sh`) | issue API |

Two numbers in the earlier record differ from the Actions API, and this document uses the API:

- #281 says run 49362837596 was "stuck for 14 h". The API shows it pending from 18:39 to 19:38 UTC on 2026-12-14, about one hour. The longest wait in that period was run 49013286200 (34.3 h).
- #281 says the current code was back "at about 19:50Z", and `_docs/problems.md` says prod ran the old image "for about 10 minutes". The job steps show the old image from 19:41:19 to 19:46:43 UTC, 5 minutes 24 seconds.

## Detection

- The failed smoke test of run 48970471791 at 19:41:44 marked the run red, but only after the old pods had already rolled out, and only because the old run's `PROD_URL` had become a redirect (#281).
- How the team noticed the rollback is unknown: the record does not say. Looked in: #281 and its comments, PR #288, `_docs/problems.md`.
- The production alarms (`_docs/alerts.md`: no healthy target, 5xx rate above 5 %, p95 latency above 1 s) watch availability and errors. An older version that still answers `/healthz` breaks none of them, so no alarm would be expected here. This is a reading of the alarm definitions, not a record: whether any alarm fired between 19:41 and 19:47 UTC is unknown (CloudWatch alarm history was not read).

## Root cause and contributing factors

1. **One workflow-level concurrency group with `cancel-in-progress: false`.** A run waiting at an environment approval keeps its place in the group indefinitely. GitHub keeps at most one pending run behind it and cancels the previous pending one, so every newer commit was dropped while the oldest one kept its slot.
2. **The approval gate did not show that a run was stale.** The approval page listed the 2-day-old run like a new one (#281 issue body).
3. **Nothing compared the commit with what production should run.** `deploy-prod` deployed whatever SHA its run carried, even one far behind `main`.
4. **The smoke test ran after the rollout.** It could only report the problem, not prevent it, and Helm's `--rollback-on-failure` reacts to pods that do not become ready, not to a failed smoke test.

## What went well

- The fix went from issue to merge in 37 minutes with the full process: a red regression test first (`98cfefe`), QA that found a real defect in the first version (the `supersede` job chose runs by run id, so a re-run of an old commit could cancel the current one), a red-team pass and a review (#281 comments).
- The new guard was proven on a real approval within minutes (run 49384934906 refused before AWS).
- The schema rule "additive only" (`_docs/deploy.md`, "Roll back") meant the old code ran safely against the newer schema.
- Since then the `supersede` path has also worked live: on 2026-12-16 the `supersede` job of run 49813533630 (13:59:25 to 13:59:31 UTC) cancelled run 49770150631 for `da47288`, which had waited at the gate since 10:03 UTC; it ended `cancelled` at 13:59:29 UTC (Actions API).

## What went wrong

- Two days of merges reached `collab-dev` but not production, and the cancelled runs did not look like a problem: a cancelled run is normal with a concurrency group.
- The only signal after the rollback was a smoke test that failed for an unrelated reason.

## Action items

| Action | Owner | Status |
|---|---|---|
| Refuse a SHA that is not the head of `main` in `build` and again in `deploy-prod`, before any AWS access (`scripts/deploy-guard.sh`, test `scripts/test-deploy-guard.sh`) | engineer, #281 | done, `83c4808`; proven live (run 49384934906) |
| Replace the workflow-level group by job-level groups; `supersede` cancels older waiting runs whose commit is not the head of `main` | engineer, #281 | done, `83c4808`; proven live 2026-12-16 (run 49813533630) |
| Test the `supersede` selection; a failed `supersede` must not skip `deploy-prod` | engineer, #291 | done, closed 2026-12-15 |
| Two builds of one SHA race on the immutable ECR tag | engineer, #290 | done, closed 2026-12-15 |
| Document how to spot and cancel a stale waiting run | engineer, #281 | done, `_docs/deploy.md` "Normal deploy" step 3 and [RUNBOOKS.md](RUNBOOKS.md#2-a-bad-or-stale-version-is-in-production) |
| Detect "production runs an older SHA than the last successful prod deploy" (no alarm covers it today) | team | open, proposed here; not filed as an issue yet |
| Fix the two numbers in `_docs/problems.md` P-16 and the #281 text (10 minutes, 14 h) | team | open, minor |

## Open questions

These need someone with AWS or GitHub admin access; the answers were not in the repository, the issues, the PRs or the Actions history:

- Did any CloudWatch alarm or Telegram message fire between 19:41 and 19:47 UTC on 2026-12-14? (`aws cloudwatch describe-alarm-history --alarm-name collab-editor-prod-5xx-rate --start-date 2026-12-14T19:30:00Z --end-date 2026-12-14T20:00:00Z --profile collab --region ap-southeast-2`, and the same for `-down` and `-latency-p95`.)
- How many requests and errors did the ALB see in those minutes (the CloudWatch RED dashboard, `obs.collabeditor.com`)?
- How did the team notice the rollback?

## Sources

- Issue #281 (body and comments, including QA, red-team, review and live evidence); PR #288.
- GitHub Actions API, workflow `Deploy` (id 447360411): runs 48970471791, 49013286200, 49362837596, 49375005627, 49384934906, 49386237671, 49770150631, 49813533630, with job and step timestamps; the run list for 2026-12-11 to 2026-12-14; the approvals of runs 48970471791 and 49375005627.
- GitHub commit and compare API for `c2d3e87`, `41510e3`, `83c4808`, `8e86708`.
- `_docs/problems.md` (P-16), `_docs/deploy.md` ("Normal deploy", "Roll back"), `_docs/alerts.md` ("Alarms"), `.github/workflows/deploy.yml` (header comment).

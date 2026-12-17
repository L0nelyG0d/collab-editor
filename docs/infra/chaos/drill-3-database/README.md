# Drill 3: production cannot reach its database (#344, #369)

Run once on 2026-12-17 in `collab-prod`, in an owner-approved window, with no deploy running, after a rehearsal on dev. The course text names database connections as an example failure.

**Failure.** The production database was closed to new connections (`ALTER DATABASE collab ALLOW_CONNECTIONS false`) and the app's 2 sessions were ended. Filling `max_connections` was not used: the app keeps its pooled connections, so `/healthz` could have stayed at 200. Dev has its own database on the same instance and was not touched. No data was changed. A timer inside the cluster would have reopened the database after 290 s.

| Event (UTC) | Time | After the first failure |
|---|---|---|
| Database closed; first failed `/healthz` | 12:46:56 | 0 s |
| 🔴 `canary-down` sent to Telegram | 12:48:25 | **89 s** (target: under 120 s) |
| 🩺 diagnosis sent | 12:48:29 | 93 s |
| Database reopened | 12:48:42 | 106 s |
| `/healthz` 200 again | 12:48:52 | outage of 116 s |
| ✅ `canary-down` sent | 12:49:49 | |
| 🔴 `down` (ALB metric) sent | 12:50:17 | 201 s, after the recovery |
| 🔴 `5xx-rate` sent | 12:51:40 | 284 s, after the recovery |

**Self-healing.** The app pod became not ready but was not restarted (`restarts=0` before, during and after). Once the database accepted connections, it was ready and serving within 10 s, with no action on the app.

**Telegram:** [alert](telegram-alert.png), [diagnosis](telegram-diagnosis.png), [recovery](telegram-recovery.png).

**Diagnosis.** Correct but broad: the text is the same as in drill 1B, so it lists the unreachable database as one of several causes and does not single it out. Its first next step does: `/healthz` answered 503, which it explains as "the app or its database". The packet already showed this outage in the ALB numbers ("healthy min 0"). It has no app logs (#370), which would have named the failing database ping.

**Notes**
- The page times are the on-call Lambda's `alert sent` lines, logged once Telegram accepted the message.
- The two ALB alarms paged after the outage was over. They read late metrics (#369).
- `/healthz` fails within seconds and the only app pod leaves the load balancer, so the whole site answers 503 during such an outage, not only the API.

Files: `timeline.txt` (script), `healthz.log` (one request every 2 to 4 s), `app-errors.txt` (counts of app error messages, no raw lines), `lambda-timeline.txt`, `alarm-history-*.json`.

`timeline.txt` counts `T0` from the start of the script, so its `T0+` offsets are 3 to 8 s larger than its clock times; this page uses the clock times. The diagnosis is the responder's rule-based packet: it has no Gemini summary.

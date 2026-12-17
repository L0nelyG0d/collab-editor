# Drill 1B repeat: time to the page with the canary (#369)

Run once on 2026-12-17 in `collab-prod` after the canary was applied (`ddedd5e`), in an owner-approved window, with no deploy running. The app was scaled to 0 and back to 1.

| Event (UTC) | Time | After the first failure |
|---|---|---|
| Scaled to 0 | 12:09:44 | |
| First failed `/healthz` | 12:09:45 | 0 s |
| 🔴 `canary-down` sent to Telegram | 12:10:55 | **70 s** (target: under 120 s) |
| 🩺 diagnosis sent | 12:10:59 | 74 s |
| 🔴 `down` (ALB metric) sent | 12:13:17 | 212 s |
| 🔴 `5xx-rate` sent | 12:13:39 | 234 s |
| Scaled back to 1 | 12:15:22 | |
| `/healthz` 200 again | 12:15:25 | outage of 340 s |
| ✅ `canary-down` sent | 12:16:19 | |
| ✅ `down` sent | 12:18:17 | |

The page times are the on-call Lambda's `alert sent` lines, logged once Telegram accepted the message. **Result: the page took 70 s**, against 3 m 46 s in the drill of 2026-12-16.

**Telegram:** [alert](telegram-alert.png), [diagnosis](telegram-diagnosis.png), [recovery](telegram-recovery.png).

**Diagnosis.** Correct but broad: it names "the prod pods are down" first, next to an unreachable database and a broken ingress, DNS or certificate. Its second next step (`kubectl get pods`) leads to the cause; the first one misleads, because it says that no pod means 502/504, while `/healthz` answered 503. It blamed no deploy and said that the ALB numbers lag (they still showed a healthy target). It has no app logs (#370).

Notes:
- The outage was planned for about 4 minutes and lasted 5 m 40 s, inside the 6-minute limit. The drill script's check for the sent pages did not work, so it waited for its own time limit.
- The four `000` lines after the recovery are 3 s timeouts of the workstation that ran the drill.
- The 5xx page is still slow: 234 s. The canary does not change that path.

Files: `timeline.txt` (script), `healthz.log` (one request every 2 to 4 s), `lambda-timeline.txt`, `alarm-history-*.json`.

`timeline.txt` counts `T0` from the start of the script, so its `T0+` offsets are 3 to 8 s larger than its clock times; this page uses the clock times. The diagnosis is the responder's rule-based packet: it has no Gemini summary.

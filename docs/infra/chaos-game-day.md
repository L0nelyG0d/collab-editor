# Chaos Game Day: drill plan (NOT RUN YET)

> **Status: not run.** Nothing in this file has been executed against AWS. It was written on 2026-12-16 for #344 without cloud access. The results table at the end is empty on purpose: fill it only with what you observe. Never copy expected values into it.

Course §3.6 asks for at least two controlled failures, each showing graceful degradation or self-healing, a phone (Telegram) alert in under 2 minutes, and an AI On-Call Responder summary (#344, `_docs/rules.md` §6). This plan has two drills:

| Drill | Failure | What it shows | Runbook |
|---|---|---|---|
| 1 | The app pod is lost (A), then the app has no pod for a few minutes (B) | self-healing (A); outage alert and diagnosis (B) | [RUNBOOKS.md, mode 1](RUNBOOKS.md#1-app-unavailable-no-ready-pod) |
| 2 | The AI provider fails | graceful degradation (circuit breaker, editor keeps working); 5xx alert and diagnosis | [RUNBOOKS.md, mode 5](RUNBOOKS.md#5-ai-provider-gemini-failing) |

## Before the game day

1. **Approval and window.** Production experiments need the owner's approval and a time window (#344 constraints, `_docs/rules.md` §1). Pick a quiet hour, tell the team in the Telegram group, and note who runs the commands and who watches the phone.
2. **Access.** AWS profile `collab`, region `ap-southeast-2`; `aws eks update-kubeconfig --profile collab --region ap-southeast-2 --name collab-editor-prod`; `kubectl auth can-i delete pods -n collab-prod` and `kubectl auth can-i patch deployments -n collab-prod` answer `yes`.
3. **Alerting is live.** The on-call Lambda's current code and IAM policy were applied on 2026-12-14 (#297, QA confirmed live); the alarms come from the same `alerts.tf` (#70). Check the three alarms exist and are `OK`, not `INSUFFICIENT_DATA`:
   ```sh
   aws cloudwatch describe-alarms --profile collab --region ap-southeast-2 \
     --alarm-name-prefix collab-editor-prod- --query 'MetricAlarms[].[AlarmName,StateValue]' --output table
   ```
4. **No deploy during the drill.** `gh run list --workflow deploy.yml --status waiting` and `--status in_progress` are empty; do not merge to `main` until the drill ends (a deploy would mix its own signal into the alarms and the responder's "recent deploy" finding).
5. **Evidence folder.** Create `docs/infra/chaos/drill-1/` and `docs/infra/chaos/drill-2/` on a branch `issue-344-chaos-evidence`. Save there: terminal logs (`tee`), `kubectl` output, alarm history JSON, and screenshots of the Telegram alert, the 🩺 diagnosis and the ✅ recovery. The repository is public, so before committing, crop, blur or cut anything that is not public: bot token, chat id, user names other than the drill accounts, AWS account id, internal pod IPs and node names (`-o wide`, events), and the `user_id` and `request_id` of any real user in app log lines (keep only the drill accounts' lines). Never commit a cookie jar or a password.
6. **Where to run.** Run every command from the repository root on that branch, so the relative `docs/infra/chaos/...` paths land in the evidence folder.
7. **Clock.** Write every time in UTC (`date -u +%H:%M:%S`). T0 is the moment the failure command returns.

## Drill 1: app pod lost

**Hypothesis.** The Deployment replaces a deleted pod without human action; the readiness probe keeps traffic off the new pod until `/healthz` passes (`templates/deployment.yaml`). Production has one app replica (`replicaCount: 1`), so the site is down until the new pod is ready. If the gap is shorter than the ALB's health check needs (3 failed checks 15 s apart, then a 1-minute datapoint, `_docs/alerts.md`), no page is expected for part A: that is a result to record, not a failure. Part B makes a longer outage on purpose so that the alert, the diagnosis and the recovery message can be measured.

**Blast radius.** Every user gets 502/503 for the length of the gap (A: expected seconds; B: about 4 minutes). Open WebSockets drop and reconnect (the client keeps unsynced edits locally). No data change.

### Part A: delete the pod (self-healing)

Terminal 1, a probe that writes one line a second:
```sh
mkdir -p docs/infra/chaos/drill-1
while true; do
  printf '%s %s\n' "$(date -u +%H:%M:%S)" \
    "$(curl -s -o /dev/null -m 3 -w '%{http_code}' https://collabeditor.com/healthz)"
  sleep 1
done | tee docs/infra/chaos/drill-1/healthz-a.log
```

Terminal 2, watch the pods:
```sh
kubectl -n collab-prod get pods -l 'app.kubernetes.io/name=collab-editor,!job-name' -w -o wide \
  | while read -r l; do printf '%s %s\n' "$(date -u +%H:%M:%S)" "$l"; done \
  | tee docs/infra/chaos/drill-1/pods-a.log
```

Terminal 3, the failure (T0 is when it returns). The `!job-name` part leaves out the pod of a failed migrate Job, which carries the same app label and is kept for inspection (`templates/migrate-job.yaml`):
```sh
date -u +%H:%M:%S; kubectl -n collab-prod delete pod -l 'app.kubernetes.io/name=collab-editor,!job-name' --wait=false; date -u +%H:%M:%S
```

Observe and write down:
- the first non-200 and the next 200 in `healthz-a.log` (the user-visible gap);
- when the new pod is `Running` and when it is `1/1 Ready` in `pods-a.log`;
- whether 🔴 `collab-editor-prod-down` arrived in Telegram, and at what time;
- `kubectl -n collab-prod get events --sort-by=.lastTimestamp | tail -20 > docs/infra/chaos/drill-1/events-a.txt`.

Stop when `/healthz` has been 200 for 2 minutes. If the pod does not come back within 5 minutes, stop the drill and follow [RUNBOOKS.md, mode 1](RUNBOOKS.md#1-app-unavailable-no-ready-pod).

### Part B: no pod for 4 minutes (alert, diagnosis, recovery)

Run this only after part A has fully recovered, and only if part A did not page (if it did, part A already has the alert evidence).

Keep terminal 1 running into a new file (`healthz-b.log`). Then:
```sh
date -u +%H:%M:%S; kubectl -n collab-prod scale deploy/collab-editor --replicas=0; date -u +%H:%M:%S   # T0
```
Wait for 🔴 `collab-editor-prod-down` and the 🩺 diagnosis reply. Restore at T0 + 4 minutes, or right after the diagnosis arrives if later, but **never later than T0 + 6 minutes**, even if no alert or diagnosis came (that is then the finding):
```sh
date -u +%H:%M:%S; kubectl -n collab-prod scale deploy/collab-editor --replicas=1
kubectl -n collab-prod rollout status deploy/collab-editor --timeout=5m; date -u +%H:%M:%S
```
`scale` changes only the replica count; the chart's value is also 1, so the next Helm deploy agrees with it. Check it is back: `kubectl -n collab-prod get deploy collab-editor -o jsonpath='{.spec.replicas}'` prints `1`.

Observe and write down:
- T0, the time of 🔴 in Telegram (target: under 2 minutes after T0), the time of 🩺, the time of ✅ after the restore;
- whether the diagnosis says pods down or `/healthz` failing, and whether it blames a deploy (it should name a deploy only if one started in the 30 minutes before);
- the alarm history:
  ```sh
  aws cloudwatch describe-alarm-history --profile collab --region ap-southeast-2 \
    --alarm-name collab-editor-prod-down --history-item-type StateUpdate \
    --start-date <T0 minus 5 min, ISO 8601 UTC> > docs/infra/chaos/drill-1/alarm-history.json
  ```

**Pass:** A: the pod was replaced with no command after the delete. B: 🔴 arrived less than 2 minutes after T0, the 🩺 reply named the outage correctly, ✅ arrived after the restore.

## Drill 2: the AI provider fails

**Hypothesis.** When Gemini fails, only the AI actions fail: they answer 503, after 5 failures in a row the per-pod circuit breaker answers `503 {"error":"ai_unavailable"}` without calling Gemini, and one trial call goes through every 30 s (`backend/ai.go`, ADR 0010). Opening, editing and saving documents keep working. Enough AI 503s against the other traffic page `collab-editor-prod-5xx-rate` (more than 5 % of at least 20 requests a minute, in 2 of 3 minutes).

**Blast radius.** AI actions fail for every user during the drill (the web editor has no AI button yet, so only API callers notice). In case A below, two rolling restarts of the app pod (`maxSurge: 1`, `maxUnavailable: 0`: no gap expected, but open WebSockets reconnect).

### Step 0: is the feature configured?

List the key names of the runtime Secret, never its values:
```sh
kubectl -n collab-prod get secret collab-editor-runtime -o json | jq -r '.data | keys[]' | grep -x GEMINI_API_KEY || echo "no key"
```
- Key present: case A (inject a failure).
- No key: case B (the feature is already off; every call answers 503 at once, before the AI rate limit).

### Case A: inject the failure with a model that does not exist

An explicit `env` entry wins over the same name from the Secret (`envFrom`), so this changes only the model, not the key:
```sh
date -u +%H:%M:%S
kubectl -n collab-prod set env deploy/collab-editor GEMINI_MODEL=chaos-drill-no-such-model
kubectl -n collab-prod rollout status deploy/collab-editor --timeout=5m; date -u +%H:%M:%S   # T0
```
Gemini is expected to answer 404 for an unknown model; the client counts a 404 as a failure (no retry), so the breaker should open after 5 calls. Record what it really answers (the `upstream_status` in the app log).

### Both cases: drive traffic and watch

Use two throwaway drill accounts (the AI limit is 20 calls per user per 15-minute window by default; registration is rate limited per address). Do not use a team member's account.
```sh
repo=$(git rev-parse --show-toplevel); mkdir -p "$repo/docs/infra/chaos/drill-2"
cd "$(mktemp -d)"   # cookie jars stay out of the repo
base=https://collabeditor.com
for u in chaos-drill-1 chaos-drill-2; do
  read -rs -p "password for $u: " pw; echo
  jq -n --arg u "$u" --arg p "$pw" '{username:$u,password:$p}' > body.json
  # register once; on 409 (exists) log in instead
  code=$(curl -s -o /dev/null -w '%{http_code}' -c "$u.jar" -H 'Content-Type: application/json' \
    -H "Origin: $base" --data @body.json "$base/api/register")
  [ "$code" = 409 ] && curl -s -o /dev/null -c "$u.jar" -H 'Content-Type: application/json' \
    -H "Origin: $base" --data @body.json "$base/api/login"
  rm body.json
  curl -s -b "$u.jar" -H 'Content-Type: application/json' -H "Origin: $base" \
    --data '{"title":"chaos drill"}' "$base/api/documents" | jq -r .id > "$u.doc"
done
```
Keep the `/healthz` probe from drill 1 running, writing to `docs/infra/chaos/drill-2/healthz-2.log`: it supplies 60 requests a minute of other traffic. Then, for 5 minutes, one AI call every 10 seconds, alternating the accounts (6 a minute, 15 per account, about 9 % of the requests):
```sh
for i in $(seq 1 30); do
  u=chaos-drill-$(( i % 2 + 1 ))
  printf '%s %s ' "$(date -u +%H:%M:%S)" "$u"
  curl -s -b "$u.jar" -H 'Content-Type: application/json' -H "Origin: $base" \
    -w ' %{http_code} %{time_total}s\n' \
    --data '{"action":"summarize","text":"Chaos drill: this text only checks the AI path."}' \
    "$base/api/documents/$(cat "$u.doc")/ai"
  sleep 10
done | tee "$repo/docs/infra/chaos/drill-2/ai-calls.log"
```
While it runs, show the degradation: in a browser, log in as a drill account, open the drill document, type, reload, and check the text persisted (screenshot). Save the app log lines: the `ai upstream` warnings (they name the error only, never the key or text) and the request records of the AI route with their status; an open breaker writes no warning of its own, only the 503 request record:
```sh
repo=$(git rev-parse --show-toplevel)   # in this second terminal too
kubectl -n collab-prod logs deploy/collab-editor --since=15m | grep -E 'ai upstream|/api/documents/\{id\}/ai' > "$repo/docs/infra/chaos/drill-2/app-log.txt"
```

Observe and write down:
- per call: status and time (case A: 503 with a short body for the first failures, then `ai_unavailable` once the breaker is open; case B: 503 `AI actions are not configured` every time);
- editing and reloading the document worked during the drill;
- the time of 🔴 `collab-editor-prod-5xx-rate` (target: under 2 minutes after the first minute that crossed 5 %) and of the 🩺 reply;
- what the diagnosis says. Expected: application errors (target 5xx), with `POST /api/documents/{id}/ai` among the routes in its app error log counts, because every 5xx response is logged at error level with its route (`logCompletion` in `backend/logging.go`) and the responder counts error-level records by route (`_docs/alerts.md`, "App log evidence"). Record it as a finding if the route is missing;
- the alarm history, as in drill 1, for `collab-editor-prod-5xx-rate`.

**Abort** (run the restore below at once, and stop the traffic loop) if any non-AI request fails with 5xx in the probe log, editing or reloading the document breaks, or `rollout status` times out.

### Restore (case A)

```sh
kubectl -n collab-prod set env deploy/collab-editor GEMINI_MODEL-
kubectl -n collab-prod rollout status deploy/collab-editor --timeout=5m
kubectl -n collab-prod get deploy collab-editor -o jsonpath='{range .spec.template.spec.containers[0].env[*]}{.name}{"\n"}{end}' | grep -x GEMINI_MODEL && echo "STILL OVERRIDDEN" || echo "restored"
```
Helm does not remove an `env` entry it did not create, so check that it is gone. Then one AI call must return 200, and ✅ must arrive for the 5xx alarm. Afterwards, in both cases: delete the drill documents (`DELETE /api/documents/{id}?permanent=1` with each account's cookie jar), delete the temporary folder with the cookie jars, and tell the owner that the two `chaos-drill-*` accounts stay in production (the API has no account deletion; note them in the results).

**Pass:** the editor kept working; AI calls failed fast with 503 (case A: the breaker opened); 🔴 arrived within 2 minutes of the alarm condition; the 🩺 reply described target 5xx; ✅ after the restore.

## Results (fill in after the drills)

| Drill | Date (UTC) | Run by | T0 | User-visible gap or failing calls | Self-healing / degradation seen | 🔴 at (T0 + s) | 🩺 correct? | ✅ at | Evidence |
|---|---|---|---|---|---|---|---|---|---|
| 1A | not run | | | | | | | | |
| 1B | not run | | | | | | | | |
| 2 | not run | | | | | | | | |

Findings and follow-up issues: none yet. After the drills, add one line per finding and link the issue that tracks it; a drill that missed its target is a finding, not a reason to change the numbers.

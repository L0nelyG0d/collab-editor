# CHANGELOG

This changelog lists every merged pull request, grouped by the day it was merged (UTC). It was generated on 2026-12-17 from the GitHub API (`pulls?state=closed`, merged only): **141 merged PRs from 2026-12-09 to 2026-12-17**.

## Iteration cycles

Requirement 1.5 asks for 3 iteration cycles under 24 hours, each driven by user feedback.

| Kind of cycle | Count | Evidence |
|---|---:|---|
| Driven by external users' feedback | **0** | No external users yet (#334). The 15 interviews (#331) are not a product iteration |
| Internal: issue labelled `bug` (opened by the team) closed within 24 h | 114 of 145 | GitHub issues with label `bug`, `closed_at − created_at` |

The internal cycles show how fast the team turns a finding into a merged fix, but they do not meet the requirement. That needs feedback from real users first (#334).

## Merged pull requests by day

### 2026-12-17 (5 PRs)

- #384 Grafana database panels: metrics-only user, fixed dashboard, trace evidence (#381)
- #382 Grafana Cloud live in production: traces on, Loki and CloudWatch settings tracked (#381)
- #380 Drill evidence: outage pages in 70 s and 89 s (#369, #344)
- #379 Canary probe for a fast production-down alert (#369)
- #378 docs: plain-language guide to the system, load testing and metrics (#377)

### 2026-12-16 (16 PRs)

- #376 Fix the #357 pin test on macOS (#375)
- #374 Telegram Bot API access-request notifications (#339)
- #372 Fix TrashPage paging tests: restoring a document draws only its row (#363)
- #371 Chaos Game Day: drill evidence and results (#344)
- #368 Close sockets on every pod after access changes (#185)
- #367 Prepare a customer interview guide and evidence worksheets (#331)
- #366 Sync the submission register, architecture and course progress (#347)
- #365 Chaos Game Day: runbooks, postmortem-01 and drill plan (#344)
- #364 Traefik Brotli/gzip compression on the app Ingress (#341)
- #362 Fix flaky DashboardPage paging tests: stop redrawing every row on each removal (#359)
- #348 OpenTelemetry traces: proxy → API → database (#117)
- #335 Cross-pod sync fan-out over PostgreSQL LISTEN/NOTIFY (#184), ADR 0001 (#176)
- #329 Job queue in PostgreSQL (#193) and RDS parameters on db.t4g.micro (#190)
- #328 Sync join: pin large values while they stream, snapshot at a large row's seq, uncompressed TOAST (#247, #256, #257)
- #327 Sync: keep awareness sent at the join gate (#255); tighten sync memory test bounds (#258)
- #219 Bound sync memory per pod: join gate, 8 MiB queue cap, staggered close (#182)

### 2026-12-15 (22 PRs)

- #326 README: the subdomains are live
- #325 Log per-pod sync and connection pool statistics (#191)
- #324 Deploy gates: every deployed image is scanned, any CRITICAL blocks, manual runs need green CI (#323)
- #322 Cluster Autoscaler can read resource.k8s.io (#321)
- #320 CPU limits for the app and the migrate Job (#319)
- #318 metrics-server add-on runs 1 replica (#317)
- #316 A failed runtime Secret apply prints no secret value (#315)
- #314 Fix horizontal scroll at 320-414 px in the editor header and on the dashboard (#313)
- #312 Editor header: title keeps 160 px with ellipsis, controls wrap instead of covering the username (#301)
- #311 server migrate logs no database host, user or server message (#299)
- #310 Secure session cookie on every HTTPS release (dev included), named __Host-session (#294)
- #309 Prod deploy only from deploy.yml on main: AWS trust checks ref and workflow, deploy-prod guards the environment settings (#296)
- #308 Test the supersede selection and never skip prod on its failure (#291)
- #307 Deploy: serialise builds per commit and tolerate a lost push race on the immutable ECR tag (#290)
- #306 Prod Terraform tests guard the TLS path: HTTPS listener, 301 redirect, ssl_policy, ACM certificate (#287)
- #305 Schema apply test: definite deadlock order under saturated traffic (#285)
- #304 HSTS on rate-limited (429) responses: hsts runs before ratelimit (#284)
- #303 PgBouncer pod stop drains without failing app queries (#234)
- #302 collab-prod refuses login and register limits looser than production's by value; chart and deploy-eks.sh refusal checked in CI (#224)
- #265 Gemini AI actions with timeout, retries and circuit breaker (#264)
- #245 Node autoscaling: node group 1 to node_max_size, Cluster Autoscaler (Pod Identity), VPC CNI prefix delegation, metrics-server (#188)
- #236 Traefik sized for 10K WebSockets: 2 replicas, PDB, memory; load-test edge overlay refused for prod (#187)

### 2026-12-14 (30 PRs)

- #298 Run the schema in a Helm pre-deploy migrate Job (#295)
- #293 Subdomains api., dev., obs. on HTTPS and explicit prod hosts (#289, #250)
- #292 SSL Labs A+ proof (docs/infra/tls-proof.png) and P-03 status
- #288 Refuse stale prod deploy runs (#281)
- #286 fix: #278 run the prod Terraform tests in CI
- #283 HSTS from Traefik on collabeditor.com (Refs #277)
- #282 Register HTTPS on collabeditor.com as deployed (P-03) and the stale-deploy incident
- #280 fix: #261 scope discardLocal to the session that made it
- #279 test: #216 pin schema version 2 (main is red)
- #276 Serve collabeditor.com over HTTPS: Route 53 zone, ACM certificate, Secure cookie (#11)
- #275 fix: #244 put the direct URL back on every way out of the PgBouncer switch
- #274 ci: #231 Semgrep rule against session state through the pooled URL
- #273 docs: #248 state the deadlock_timeout bounds of the schema apply
- #272 ci: #192 frontend bundle size budget
- #271 test: #216 pin the hash of each schema version so a missed bump fails
- #270 fix: #203 judge DB_MIN_CONNS against the maximum in effect
- #269 Specs and ADRs: docs/specs and docs/adr (#268)
- #267 Load-test editor persona batches keystrokes like the client after #218 (#235)
- #266 fix: #214 refuse NUL and invalid UTF-8 text before it reaches SQL
- #263 Skills inventory: pinned GitHub skills installer and two custom skills (#262)
- #260 fix: #222 and #223 bound database rate-limit admissions
- #259 Drain collaboration edits on leave and verify stored flushes
- #230 In-cluster PgBouncer between the app and RDS, off by default (#186)
- #218 Coalesce outgoing sync updates on the client (#181)
- #217 Share login/register limits across pods; one trash purge per cluster (#183)
- #213 feat: #180 live write in one round trip with O(1) owner storage check
- #201 Page GET /api/documents and make it use indexes (#179)
- #196 fix: #178 skip the schema DDL at start when the schema is current
- #195 feat: #177 configurable database pool size and timeouts (DB_MAX_CONNS)
- #194 feat: #175 load-test suite for 1K-100K users

### 2026-12-12 (28 PRs)

- #174 fix: #92 read the update log size from a trigger-kept counter
- #173 fix: #111 remove the focus and stale-name races behind the VersionsPanel flakes
- #172 fix: #90 finish offline log out locally and forget the profile on session end
- #171 fix: #88 keep the unsynced mark while this tab holds unacked edits
- #170 fix: #89 list unsynced document titles safely in the log out warning
- #169 feat: #167 close remaining responder eval rubric gaps
- #168 fix: #149 release sync session resources on panic
- #166 feat: #157 harden offline responder evals
- #165 Validate FinOps attribution, dates, and pricing
- #164 test: #151 pin that snapshots count only for the owner
- #163 test: #94 pin transfer limits on the new owner with versions
- #162 test: #150 pin that storage usage counts each byte once
- #161 test: #153 pin the Secure cookie attribute
- #158 Export RDS PostgreSQL logs to CloudWatch with short retention
- #156 Build the local AI agent FinOps dashboard
- #155 Deterministic evals for the AI On-Call Responder
- #154 List all version deletion database tests in known-skips
- #152 Suppress Semgrep cookie false positives in ratelimit (#142)
- #143 #62: triage the Semgrep baseline findings
- #140 fix: #121 log handler panics with the request IDs (500, ERROR) instead of net/http plain text
- #139 test: #93 pin who a version counts for, and that the trash counts, in the storage usage query
- #138 test: #91 cover the transfer and copy races of the storage limit
- #132 #118: on-call responder reads app error logs from Grafana Cloud Loki
- #131 fix: #86 refuse unsafe or never-matching TRUSTED_PROXIES entries
- #126 feat: #116 pod metrics and logs to Grafana Cloud Free (one Alloy pod), DB panels via read-only CloudWatch role
- #123 RED dashboard in CloudWatch from ALB metrics (#115)
- #122 fix: disclose missing alarm timestamp in on-call diagnosis (#107)
- #120 Structured JSON logs with trace_id and user_id (#114)

### 2026-12-11 (27 PRs)

- #113 Lock the hashicorp/archive provider for the prod alerts
- #112 Move P-10 to solved after #43
- #109 Send all on-call pages before diagnoses
- #106 Anchor on-call metrics at the alarm time
- #103 Delete saved versions (#43)
- #102 test: #99 pin the forwarded-hop cap (to main)
- #101 Document the trusted-editor decision
- #100 test: #99 cover the X-Forwarded-For hop cap
- #98 Move P-05 to solved after the dev/prod split
- #97 fix: bound X-Forwarded-For parsing in clientIP (#85)
- #84 Limit logins per client behind the load balancer
- #83 Ask before log out deletes unsynced edits of closed documents
- #82 Keep the API spec strict for nullable Document and Member fields (#64)
- #81 Keep the quota query a fixed SQL template (#67)
- #80 Cover a transfer refused by the new owner's byte quota (#68)
- #78 Bring six frontend functions under the complexity limit
- #77 Reduce Go function complexity and resolve Staticcheck findings
- #76 Make unused frontend exports module-private
- #75 Handle unchecked backend errors reported by errcheck
- #74 Make the comments panel test's resolve step explicit
- #73 AI On-Call Responder: read-only diagnosis replied to each alert
- #72 Production outage and SLO alerts to Telegram
- #45 Separate dev and prod deploy access and database users
- #42 Guard the dev database URL and add the deploy guide
- #41 Limit documents, versions and storage per user
- #38 Add browser tests for the main flows
- #37 Resync a room when another server wrote to its document

### 2026-12-10 (9 PRs)

- #69 Add defensive red-team QA role and review skill
- #66 Document the TDD bug-to-regression loop
- #65 Add zero-drift contract gates
- #57 Add anti-slop quality gates in CI
- #56 Plan section 2.7: advanced AI-native challenges
- #48 Document course labels and tagging
- #40 Add the problem register and team handoff rules
- #35 Add improvement proposals
- #34 Add the architecture map and end-to-end logic docs

### 2026-12-09 (4 PRs)

- #26 Fix OIDC trust (immutable subjects) and ECR push permission (Refs #11)
- #25 AWS deployment: Terraform, EKS, RDS, Helm (Refs #11)
- #24 Add agent rules for AWS deployment work (Closes #23)
- #22 Add CI quality gates (Refs #2)

# Grafana Cloud in production: evidence (#381)

Set up on 2026-12-17 for `final-project-requirements.md` §3.5. Grafana Cloud is the approved equivalent; the choice and the cost comparison are in [`_docs/alerts.md`](../../../_docs/alerts.md) ("Grafana Cloud" and "Traces").

| Signal | Path | Evidence |
|---|---|---|
| Logs | app JSON on stdout → Alloy → Loki | [loki-logs.png](loki-logs.png): `http request` records with `trace_id` and `request_id` |
| Log ↔ trace ↔ user | app → OTLP/HTTP → Tempo; the same `trace_id` in the log | [loki-log-trace-user.png](loki-log-trace-user.png): `GET /api/documents/{id}` with `trace_id` `42cad2642e720305b96e70f5b5382f9d`, `span_id` and `user_id`. [tempo-trace.png](tempo-trace.png): the same ID in Tempo, the API span (1.94 ms) with its two `SELECT` spans |
| Pod metrics (USE) | kubelet cAdvisor → Alloy → Prometheus | [dashboard-pods.png](dashboard-pods.png), taken about 10 minutes after the install, so the lines are short |
| Database metrics | RDS → CloudWatch → Grafana, as a metrics-only IAM user | [dashboard-database.png](dashboard-database.png): CPU, connections and free memory over 6 hours |
| On-call diagnosis reads Loki | on-call Lambda → Loki (`logs:read` token in SSM) | [telegram-diagnosis-with-logs.png](telegram-diagnosis-with-logs.png): `App error logs (15 min): 0 error records`. A test alert, not an outage |

**Not shown here yet**
- A span of the proxy: Traefik's tracing stays off (#358), so a trace starts at the API.
- A diagnosis that lists failing routes: there were no errors during the test.

# Grafana Cloud in production: evidence (#381)

Set up on 2026-12-17 for `final-project-requirements.md` §3.5. Grafana Cloud is the approved equivalent; the choice and the cost comparison are in [`_docs/alerts.md`](../../../_docs/alerts.md) ("Grafana Cloud" and "Traces").

| Signal | Path | Evidence |
|---|---|---|
| Logs | app JSON on stdout → Alloy → Loki | [loki-logs.png](loki-logs.png): `http request` records with `trace_id` and `request_id` |
| Pod metrics (USE) | kubelet cAdvisor → Alloy → Prometheus | [dashboard-pods.png](dashboard-pods.png), taken about 10 minutes after the install, so the lines are short |
| On-call diagnosis reads Loki | on-call Lambda → Loki (`logs:read` token in SSM) | [telegram-diagnosis-with-logs.png](telegram-diagnosis-with-logs.png): `App error logs (15 min): 0 error records`. A test alert, not an outage |

**Not shown here yet**
- Traces in Tempo: the app sends them from the first deploy that includes #381.
- Database panels: they need the CloudWatch role of #381.
- A diagnosis that lists failing routes: there were no errors during the test.

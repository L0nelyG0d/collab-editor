# Grafana Cloud settings of the on-call responder (#370, #381): where it reads
# app error logs. Tracked on purpose and loaded automatically by every
# plan/apply in this directory, so a run without -var flags does not set them
# back to empty. Not secrets; the logs:read token is only in SSM.
oncall_loki_url  = "https://logs-prod-026.grafana.net"
oncall_loki_user = "1926315"

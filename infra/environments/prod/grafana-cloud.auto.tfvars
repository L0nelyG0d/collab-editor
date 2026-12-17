# Grafana Cloud IDs for the CloudWatch role in observability.tf (#116, #130).
#
# Tracked on purpose and loaded automatically by every plan/apply in this
# directory, so a run without -var flags never deletes the role. Neither value
# is a secret: AWS treats the External ID as not secret, and the account ID is
# Grafana's own. Copy both from the "Grafana Assume Role" instructions box on
# the CloudWatch data source's Settings tab (_docs/alerts.md, step 8) and
# commit them. While both are null the role is not created.

grafana_cloud_aws_account_id = "008923505280"
grafana_cloud_external_id    = "1968542"

# On-call log evidence (#370, #381): where the responder reads app error logs.
# Not secrets; the logs:read token is only in SSM. Tracked so that a later
# apply does not set them back to empty.
oncall_loki_url  = "https://logs-prod-026.grafana.net"
oncall_loki_user = "1926315"

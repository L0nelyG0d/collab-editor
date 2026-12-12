# Grafana Cloud IDs for the CloudWatch role in observability.tf (#116, #130).
#
# Tracked on purpose and loaded automatically by every plan/apply in this
# directory, so a run without -var flags never deletes the role. Neither value
# is a secret: AWS treats the External ID as not secret, and the account ID is
# Grafana's own. Copy both from the "Grafana Assume Role" instructions box on
# the CloudWatch data source's Settings tab (_docs/alerts.md, step 8) and
# commit them. While both are null the role is not created.

grafana_cloud_aws_account_id = null
grafana_cloud_external_id    = null

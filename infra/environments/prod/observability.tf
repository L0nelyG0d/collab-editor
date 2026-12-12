# Observability for the prod cluster (#116 pod/DB metrics, #118 pod logs).
#
# Pod metrics and pod logs go to Grafana Cloud Free through one Grafana Alloy
# pod (deploy/k8s/alloy-values.yaml, installed with Helm like Traefik). Nothing
# for that lives in Terraform: the Grafana Cloud token stays in a Kubernetes
# Secret the owner creates, so it is never in this repo or in Terraform state.
# See _docs/alerts.md, "Grafana Cloud".
#
# The DB panels stay in CloudWatch: RDS already publishes AWS/RDS metrics, and
# this one dashboard (3 metrics) is inside CloudWatch's free allowance of
# 3 custom dashboards with up to 50 metrics each. No other dashboard exists in
# this repo.

locals {
  db_metrics = ["CPUUtilization", "DatabaseConnections", "FreeableMemory"]
}

resource "aws_cloudwatch_dashboard" "db" {
  dashboard_name = "${local.name}-db"
  dashboard_body = jsonencode({
    widgets = [for i, m in local.db_metrics : {
      type   = "metric"
      x      = i * 8
      y      = 0
      width  = 8
      height = 6
      properties = {
        title   = "DB ${m}"
        region  = var.aws_region
        view    = "timeSeries"
        stat    = "Average"
        period  = 300
        metrics = [["AWS/RDS", m, "DBInstanceIdentifier", aws_db_instance.main.identifier]]
      }
    }]
  })
}

# Observability for the prod cluster (#116 pod/DB metrics, #118 pod logs).
#
# Pod metrics and pod logs go to Grafana Cloud Free through one Grafana Alloy
# pod (deploy/k8s/alloy-values.yaml, installed with Helm like Traefik). Nothing
# for that lives in Terraform: the Grafana Cloud token stays in a Kubernetes
# Secret the owner creates, so it is never in this repo or in Terraform state.
#
# The DB panels sit on the same Grafana dashboard as the pod panels
# (deploy/grafana/collab-editor-prod.json, user decision "Move them to
# Grafana"). Grafana Cloud reads the RDS metrics from CloudWatch by assuming
# the read-only role below ("Grafana Assume Role"). See _docs/alerts.md,
# "Grafana Cloud".
#
# The role is created only once both variables are set, so CI validate needs
# no values. The values live in the tracked grafana-cloud.auto.tfvars next to
# this file (#130), which Terraform loads on every plan/apply, so a run
# without -var flags keeps the role. The owner copies both from the
# instructions box on the CloudWatch data source's Settings tab in Grafana
# Cloud and commits them there.

variable "grafana_cloud_aws_account_id" {
  description = "Grafana Cloud's AWS account ID, as shown in the CloudWatch data source's Grafana Assume Role instructions box."
  type        = string
  default     = null

  validation {
    condition     = var.grafana_cloud_aws_account_id == null || can(regex("^[0-9]{12}$", var.grafana_cloud_aws_account_id))
    error_message = "grafana_cloud_aws_account_id must be a 12-digit AWS account ID."
  }
}

variable "grafana_cloud_external_id" {
  description = "External ID unique to the Grafana Cloud stack, as shown in the same instructions box."
  type        = string
  default     = null
}

locals {
  grafana_cloudwatch_enabled = var.grafana_cloud_aws_account_id != null && var.grafana_cloud_external_id != null
}

resource "aws_iam_role" "grafana_cloudwatch" {
  count = local.grafana_cloudwatch_enabled ? 1 : 0

  name        = "${local.name}-grafana-cloudwatch"
  description = "Grafana Cloud reads CloudWatch metrics (RDS panels, #116). Read-only."

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRole"
      Principal = { AWS = "arn:aws:iam::${var.grafana_cloud_aws_account_id}:root" }
      Condition = { StringEquals = { "sts:ExternalId" = var.grafana_cloud_external_id } }
    }]
  })
}

# Metric reads only: no logs, no alarms, no write action. These CloudWatch
# read actions support no resource-level scoping, so Resource is "*".
# ec2:DescribeRegions only fills the data source's region list.
resource "aws_iam_role_policy" "grafana_cloudwatch" {
  count = local.grafana_cloudwatch_enabled ? 1 : 0

  name = "cloudwatch-metrics-read"
  role = aws_iam_role.grafana_cloudwatch[0].id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect = "Allow"
      Action = [
        "cloudwatch:GetMetricData",
        "cloudwatch:ListMetrics",
        "ec2:DescribeRegions",
      ]
      Resource = "*"
    }]
  })
}

output "grafana_cloudwatch_role_arn" {
  description = "Paste into the Grafana Cloud CloudWatch data source as Assume Role ARN."
  value       = one(aws_iam_role.grafana_cloudwatch[*].arn)
}

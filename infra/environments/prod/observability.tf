# Observability for the prod cluster (#116 pod/DB metrics, #118 pod logs).
#
# Pod metrics and pod logs go to Grafana Cloud Free through one Grafana Alloy
# pod (deploy/k8s/alloy-values.yaml, installed with Helm like Traefik). Nothing
# for that lives in Terraform: the Grafana Cloud token stays in a Kubernetes
# Secret the owner creates, so it is never in this repo or in Terraform state.
#
# The DB panels sit on the same Grafana dashboard as the pod panels
# (deploy/grafana/collab-editor-prod.json, user decision "Move them to
# Grafana"). Grafana Cloud reads the RDS metrics from CloudWatch as the user
# below. See _docs/alerts.md, "Grafana Cloud".
#
# Why a user with an access key and not a role ("Grafana Assume Role"): AWS
# attaches a resource control policy to this account
# (ManagedAccountResourceControlPolicy) that denies sts:* to principals outside
# our organization, and it cannot be changed. The role was tried on 2026-12-17
# and Grafana got AccessDenied (#381).
#
# The access key is created in the console and pasted into Grafana by the
# owner, so its secret is never in this repo or in Terraform state. Metric reads only:
# no logs, no alarms, no write action. These read actions support no
# resource-level scoping, so Resource is "*". ec2:DescribeRegions only fills
# the data source's region list.
resource "aws_iam_user" "grafana_metrics" {
  name = "${local.name}-grafana-metrics"

  # The console stores an access key's description as a tag of the user.
  lifecycle {
    ignore_changes = [tags, tags_all]
  }
}

# The Deny is needed: a resource policy in the same account can allow more than
# this policy does (the default policy of an SNS topic lets every principal of
# the account publish, subscribe and delete). An explicit Deny overrides it, and
# any policy attached to the user later.
locals {
  grafana_metrics_actions = [
    "cloudwatch:GetMetricData",
    "cloudwatch:ListMetrics",
    "ec2:DescribeRegions",
  ]
}

resource "aws_iam_user_policy" "grafana_metrics" {
  name = "cloudwatch-metrics-read"
  user = aws_iam_user.grafana_metrics.name
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid       = "ReadMetrics"
        Effect    = "Allow"
        Action    = local.grafana_metrics_actions
        Resource  = "*"
        Condition = { StringEquals = { "aws:RequestedRegion" = var.aws_region } }
      },
      {
        Sid       = "DenyEverythingElse"
        Effect    = "Deny"
        NotAction = local.grafana_metrics_actions
        Resource  = "*"
      },
    ]
  })
}

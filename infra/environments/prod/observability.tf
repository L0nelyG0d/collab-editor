# Container Insights for the prod cluster (#116 pod metrics, #118 pod logs).
# One agent set (the amazon-cloudwatch-observability addon: CloudWatch agent
# for metrics, Fluent Bit for logs) feeds both, so logs are shipped once.
# Standard mode, not enhanced: billed per custom metric and per GB of logs,
# not per observation. Application Signals and traces (#117) are left off by
# replacing the agent's default config with Kubernetes metrics only.

locals {
  ci_prefix      = "/aws/containerinsights/${aws_eks_cluster.main.name}"
  prod_namespace = "collab-prod"

  # Pod metrics for the prod namespace, one line per pod.
  pod_search = "{ContainerInsights,ClusterName,Namespace,PodName} ClusterName=\"${aws_eks_cluster.main.name}\" Namespace=\"${local.prod_namespace}\""
}

# Created before the addon so these retentions apply instead of "never expire"
# (Fluent Bit and the agent would otherwise create the groups themselves).
resource "aws_cloudwatch_log_group" "ci_application" {
  # Pod stdout/stderr: the on-call evidence group (#118).
  name              = "${local.ci_prefix}/application"
  retention_in_days = 7
}

resource "aws_cloudwatch_log_group" "ci_performance" {
  # EMF records the metrics are extracted from; the metrics outlive them.
  name              = "${local.ci_prefix}/performance"
  retention_in_days = 1
}

resource "aws_cloudwatch_log_group" "ci_dataplane" {
  # kubelet/containerd logs, shipped by the addon's default Fluent Bit config.
  name              = "${local.ci_prefix}/dataplane"
  retention_in_days = 1
}

resource "aws_cloudwatch_log_group" "ci_host" {
  # Node system logs, shipped by the addon's default Fluent Bit config.
  name              = "${local.ci_prefix}/host"
  retention_in_days = 1
}

# The addon's pods use the node role (no IRSA/Pod Identity on this cluster).
resource "aws_iam_role_policy_attachment" "node_cloudwatch_agent" {
  role       = aws_iam_role.eks_node.name
  policy_arn = "arn:${data.aws_partition.current.partition}:iam::aws:policy/CloudWatchAgentServerPolicy"
}

resource "aws_eks_addon" "cloudwatch_observability" {
  cluster_name                = aws_eks_cluster.main.name
  addon_name                  = "amazon-cloudwatch-observability"
  resolve_conflicts_on_create = "OVERWRITE"
  resolve_conflicts_on_update = "OVERWRITE"

  configuration_values = jsonencode({
    agent = {
      config = {
        logs = {
          metrics_collected = {
            kubernetes = { enhanced_container_insights = false }
          }
        }
      }
    }
    containerLogs = { enabled = true }
  })

  depends_on = [
    aws_eks_node_group.main,
    aws_iam_role_policy_attachment.node_cloudwatch_agent,
    aws_cloudwatch_log_group.ci_application,
    aws_cloudwatch_log_group.ci_performance,
    aws_cloudwatch_log_group.ci_dataplane,
    aws_cloudwatch_log_group.ci_host,
  ]
}

# USE dashboard (#116): pod and node utilization/saturation/errors plus the
# production DB on one page. RDS already publishes AWS/RDS metrics: no collector.
locals {
  use_pod_widgets = [
    { title = "Pod CPU % of limit", expr = "SEARCH('${local.pod_search} MetricName=\"pod_cpu_utilization_over_pod_limit\"', 'Average', 300)" },
    { title = "Pod memory % of limit", expr = "SEARCH('${local.pod_search} MetricName=\"pod_memory_utilization_over_pod_limit\"', 'Average', 300)" },
    { title = "Pod CPU / memory requests % of node", expr = "SEARCH('${local.pod_search} MetricName=(\"pod_cpu_reserved_capacity\" OR \"pod_memory_reserved_capacity\")', 'Average', 300)" },
    { title = "Container restarts (errors)", expr = "SEARCH('${local.pod_search} MetricName=\"pod_number_of_container_restarts\"', 'Maximum', 300)" },
    { title = "Node CPU / memory / disk % (saturation)", expr = "SEARCH('{ContainerInsights,ClusterName} ClusterName=\"${aws_eks_cluster.main.name}\" MetricName=(\"node_cpu_utilization\" OR \"node_memory_utilization\" OR \"node_filesystem_utilization\")', 'Average', 300)" },
  ]
  use_rds_metrics = ["CPUUtilization", "DatabaseConnections", "FreeableMemory"]
}

resource "aws_cloudwatch_dashboard" "use" {
  dashboard_name = "${local.name}-use"
  dashboard_body = jsonencode({
    widgets = concat(
      [for i, w in local.use_pod_widgets : {
        type   = "metric"
        x      = (i % 2) * 12
        y      = floor(i / 2) * 6
        width  = 12
        height = 6
        properties = {
          title   = w.title
          region  = var.aws_region
          view    = "timeSeries"
          metrics = [[{ expression = w.expr, id = "e1", period = 300 }]]
        }
      }],
      [for i, m in local.use_rds_metrics : {
        type   = "metric"
        x      = i * 8
        y      = 18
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
      }],
    )
  })
}

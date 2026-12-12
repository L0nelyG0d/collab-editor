# Production RED dashboard (Rate, Errors, Duration; course §3.5) from the
# existing ALB metrics. One dashboard, no new metrics: it reads the same load
# balancer and target group as the alarms in alerts.tf (local.alb_dimensions,
# local.target_group_dimensions), so panels and pages always describe the same
# production traffic.
#
# Rates are divided by PERIOD(), so the units stay correct when CloudWatch
# widens the period for long time ranges. The 5xx rate divides by
# RequestCount + HTTPCode_ELB_5XX_Count, because RequestCount leaves out 5xx
# the ALB returns itself when no target is reached (a full outage would
# otherwise show 0 %). It is 0 % in periods with no requests and no ELB 5xx,
# instead of a division by zero.
#
# Cost: CloudWatch bills per dashboard per month beyond the free allowance.
# The owner checks the dashboard budget and pricing before apply (see the PR
# for #115).

locals {
  red_alb    = local.alb_dimensions.LoadBalancer
  red_tg     = local.target_group_dimensions.TargetGroup
  red_region = var.aws_region
}

resource "aws_cloudwatch_dashboard" "red" {
  dashboard_name = "${local.name}-red"

  dashboard_body = jsonencode({
    widgets = [
      {
        type   = "text"
        x      = 0
        y      = 0
        width  = 24
        height = 2
        properties = {
          markdown = "## ${local.name} RED (production ALB)\nRate, errors and duration from the load balancer. Same metrics as the alarms in `alerts.tf`. Total 5xx rate counts ALB-generated 5xx in the denominator too (RequestCount leaves out requests that never reach a target), so an outage shows 100 %, not 0 %. It is 0 % when there are no requests."
        }
      },
      {
        type   = "metric"
        x      = 0
        y      = 2
        width  = 12
        height = 6
        properties = {
          title  = "Rate: requests per second"
          region = local.red_region
          view   = "timeSeries"
          period = 60
          stat   = "Sum"
          metrics = [
            ["AWS/ApplicationELB", "RequestCount", "LoadBalancer", local.red_alb, { id = "requests", visible = false }],
            [{ id = "rps", expression = "FILL(requests, 0) / PERIOD(requests)", label = "Requests (req/s)" }],
          ]
          yAxis = { left = { label = "req/s", min = 0, showUnits = false } }
        }
      },
      {
        type   = "metric"
        x      = 12
        y      = 2
        width  = 12
        height = 6
        properties = {
          title  = "Errors: 5xx responses per minute"
          region = local.red_region
          view   = "timeSeries"
          period = 60
          stat   = "Sum"
          metrics = [
            ["AWS/ApplicationELB", "HTTPCode_ELB_5XX_Count", "LoadBalancer", local.red_alb, { id = "elb5xx", visible = false }],
            ["AWS/ApplicationELB", "HTTPCode_Target_5XX_Count", "LoadBalancer", local.red_alb, { id = "target5xx", visible = false }],
            [{ id = "elb5xx_pm", expression = "60 * FILL(elb5xx, 0) / PERIOD(elb5xx)", label = "ALB 5xx (count/min)" }],
            [{ id = "target5xx_pm", expression = "60 * FILL(target5xx, 0) / PERIOD(target5xx)", label = "Target 5xx (count/min)" }],
          ]
          yAxis = { left = { label = "count/min", min = 0, showUnits = false } }
        }
      },
      {
        type   = "metric"
        x      = 0
        y      = 8
        width  = 12
        height = 6
        properties = {
          title  = "Errors: total 5xx rate (ALB + target)"
          region = local.red_region
          view   = "timeSeries"
          period = 60
          stat   = "Sum"
          metrics = [
            ["AWS/ApplicationELB", "RequestCount", "LoadBalancer", local.red_alb, { id = "req", visible = false }],
            ["AWS/ApplicationELB", "HTTPCode_ELB_5XX_Count", "LoadBalancer", local.red_alb, { id = "e5xx", visible = false }],
            ["AWS/ApplicationELB", "HTTPCode_Target_5XX_Count", "LoadBalancer", local.red_alb, { id = "t5xx", visible = false }],
            [{ id = "err_pct", expression = "IF(FILL(req, 0) + FILL(e5xx, 0) > 0, 100 * (FILL(t5xx, 0) + FILL(e5xx, 0)) / (FILL(req, 0) + FILL(e5xx, 0)), 0)", label = "5xx share of requests (%)" }],
          ]
          yAxis = { left = { label = "%", min = 0, showUnits = false } }
          annotations = {
            horizontal = [{ label = "Alarm threshold (${var.alert_5xx_percent} %)", value = var.alert_5xx_percent }]
          }
        }
      },
      {
        type   = "metric"
        x      = 12
        y      = 8
        width  = 12
        height = 6
        properties = {
          title  = "Duration: TargetResponseTime p50 / p95 / p99"
          region = local.red_region
          view   = "timeSeries"
          period = 60
          metrics = [
            ["AWS/ApplicationELB", "TargetResponseTime", "LoadBalancer", local.red_alb, { stat = "p50", label = "p50 (s)" }],
            ["AWS/ApplicationELB", "TargetResponseTime", "LoadBalancer", local.red_alb, { stat = "p95", label = "p95 (s)" }],
            ["AWS/ApplicationELB", "TargetResponseTime", "LoadBalancer", local.red_alb, { stat = "p99", label = "p99 (s)" }],
          ]
          yAxis = { left = { label = "seconds", min = 0, showUnits = false } }
          annotations = {
            horizontal = [{ label = "p95 SLO (${var.alert_latency_p95_seconds} s)", value = var.alert_latency_p95_seconds }]
          }
        }
      },
      {
        type   = "metric"
        x      = 0
        y      = 14
        width  = 24
        height = 5
        properties = {
          title  = "Saturation: healthy targets"
          region = local.red_region
          view   = "timeSeries"
          period = 60
          metrics = [
            ["AWS/ApplicationELB", "HealthyHostCount", "TargetGroup", local.red_tg, "LoadBalancer", local.red_alb, { stat = "Minimum", label = "Healthy hosts (count, minimum)" }],
          ]
          yAxis = { left = { label = "hosts", min = 0, showUnits = false } }
          annotations = {
            horizontal = [{ label = "Down below 1", value = 1 }]
          }
        }
      },
    ]
  })
}

output "red_dashboard_name" { value = aws_cloudwatch_dashboard.red.dashboard_name }

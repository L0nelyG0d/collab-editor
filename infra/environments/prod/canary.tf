# Fast "production is down" signal (#369, course §3.6: phone alert in under 2 minutes).
#
#   EventBridge (every minute) → Lambda (infra/lambda/canary) probes the public
#   /healthz every 15 s → high-resolution metric → alarm → the alerts topic of alerts.tf
#
# The alarms in alerts.tf read the ALB's one-minute metrics, which CloudWatch
# evaluated 3 minutes late in the drill of 2026-12-16; they stay as a second,
# independent path. The canary sees what users see: DNS, TLS, the ALB, Traefik,
# the app and its database. It does not see errors of single routes.
# Design, timing and cost: _docs/alerts.md. Without a domain there is nothing to probe.

locals {
  canary_name      = "${local.name}-canary"
  canary_namespace = "CollabEditor/Canary"
  canary_count     = var.domain_name == null ? 0 : 1
}

data "archive_file" "canary" {
  type             = "zip"
  source_dir       = "${path.module}/../../lambda/canary/src"
  output_path      = "${path.module}/.terraform/build/canary.zip"
  excludes         = ["__pycache__"]
  output_file_mode = "0666"
}

resource "aws_cloudwatch_log_group" "canary" {
  count             = local.canary_count
  name              = "/aws/lambda/${local.canary_name}"
  retention_in_days = 7
}

resource "aws_iam_role" "canary" {
  count = local.canary_count
  name  = local.canary_name
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "lambda.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy" "canary" {
  count = local.canary_count
  name  = "${local.canary_name}-minimal"
  role  = aws_iam_role.canary[0].id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid      = "OwnLogs"
        Effect   = "Allow"
        Action   = ["logs:CreateLogStream", "logs:PutLogEvents"]
        Resource = "${aws_cloudwatch_log_group.canary[0].arn}:*"
      },
      {
        # PutMetricData has no resource-level permissions; the condition limits it
        # to the canary's own namespace.
        Sid       = "PublishProbeMetric"
        Effect    = "Allow"
        Action    = "cloudwatch:PutMetricData"
        Resource  = "*"
        Condition = { StringEquals = { "cloudwatch:namespace" = local.canary_namespace } }
      },
    ]
  })
}

# One invocation runs for about 46 s (probes at 0, 15, 30 and 45 s), at most about 56 s.
resource "aws_lambda_function" "canary" {
  count            = local.canary_count
  function_name    = local.canary_name
  description      = "Probes the public /healthz of ${local.name} every 15 s and publishes the result"
  role             = aws_iam_role.canary[0].arn
  runtime          = "python3.13"
  handler          = "canary.handler"
  filename         = data.archive_file.canary.output_path
  source_code_hash = data.archive_file.canary.output_base64sha256
  timeout          = 60
  memory_size      = 128

  environment {
    variables = {
      PROBE_URL        = "https://${var.domain_name}/healthz"
      METRIC_NAMESPACE = local.canary_namespace
      ENVIRONMENT      = var.environment
    }
  }

  depends_on = [aws_cloudwatch_log_group.canary, aws_iam_role_policy.canary]
}

# No retries: the next minute's invocation is the retry.
resource "aws_lambda_function_event_invoke_config" "canary" {
  count                        = local.canary_count
  function_name                = aws_lambda_function.canary[0].function_name
  maximum_retry_attempts       = 0
  maximum_event_age_in_seconds = 60
}

resource "aws_cloudwatch_event_rule" "canary" {
  count               = local.canary_count
  name                = local.canary_name
  description         = "Runs the production canary every minute"
  schedule_expression = "rate(1 minute)"
}

resource "aws_cloudwatch_event_target" "canary" {
  count = local.canary_count
  rule  = aws_cloudwatch_event_rule.canary[0].name
  arn   = aws_lambda_function.canary[0].arn
}

resource "aws_lambda_permission" "canary_from_events" {
  count         = local.canary_count
  statement_id  = "AllowSchedule"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.canary[0].function_name
  principal     = "events.amazonaws.com"
  source_arn    = aws_cloudwatch_event_rule.canary[0].arn
}

# A failed probe in each of two 30 s periods in a row. One short gap (a pod
# replaced in 4 s, drill 1A) touches one period and pages nobody. Missing data
# keeps the state: a stopped canary is not an outage. prod_canary_silent reports
# it, and the ALB alarm (prod_down) still covers an outage meanwhile.
resource "aws_cloudwatch_metric_alarm" "prod_canary_down" {
  count               = local.canary_count
  alarm_name          = "${local.name}-canary-down"
  alarm_description   = "Production is down for users: https://${var.domain_name}/healthz does not answer 200."
  namespace           = local.canary_namespace
  metric_name         = "ProbeSuccess"
  dimensions          = { Environment = var.environment }
  statistic           = "Minimum"
  period              = 30
  evaluation_periods  = 2
  datapoints_to_alarm = 2
  comparison_operator = "LessThanThreshold"
  threshold           = 1
  treat_missing_data  = "ignore"
  alarm_actions       = [aws_sns_topic.alerts.arn]
  ok_actions          = [aws_sns_topic.alerts.arn]
}

# The canary itself stopped: throttled, failing, or its rule disabled. Read from
# its own metric, so it covers every cause. Two 5-minute periods without a result;
# CloudWatch may reuse older results first, so the page can take 15-20 minutes.
resource "aws_cloudwatch_metric_alarm" "prod_canary_silent" {
  count               = local.canary_count
  alarm_name          = "${local.name}-canary-silent"
  alarm_description   = "The production canary publishes no results. Not an outage by itself, but one would page minutes later."
  namespace           = local.canary_namespace
  metric_name         = "ProbeSuccess"
  dimensions          = { Environment = var.environment }
  statistic           = "SampleCount"
  period              = 300
  evaluation_periods  = 2
  datapoints_to_alarm = 2
  comparison_operator = "LessThanThreshold"
  threshold           = 1
  treat_missing_data  = "breaching"
  alarm_actions       = [aws_sns_topic.alerts.arn]
  ok_actions          = [aws_sns_topic.alerts.arn]
}

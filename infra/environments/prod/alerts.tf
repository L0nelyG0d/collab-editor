# Production outage and SLO alerts to Telegram (course §2.4, §3.5) and the
# AI On-Call Responder that replies to each alert with a diagnostic packet.
#
#   ALB metrics → CloudWatch alarms → SNS → Lambda (infra/lambda/oncall) → Telegram
#                                             └─ read-only: ALB metrics, public GitHub
#                                                commits/deploys, optional Gemini summary
#
# Dev has no public Ingress (values-dev.yaml), so the ALB carries production
# traffic only and these alarms describe production.
#
# The Telegram bot token and chat id live in the Secrets Manager secret below.
# Terraform creates the secret WITHOUT a value, so the token never enters git
# or the Terraform state; the repository owner sets it once (_docs/alerts.md).
# Design, thresholds, cost and runbooks: _docs/alerts.md.

variable "alert_5xx_percent" {
  description = "Alarm when 5xx responses exceed this share of requests (percent)."
  type        = number
  default     = 5
}

variable "alert_min_requests_per_minute" {
  description = "Ignore the 5xx rate in minutes with fewer requests, so one failed request at night does not page anyone."
  type        = number
  default     = 20
}

variable "alert_latency_p95_seconds" {
  description = "Latency SLO: alarm when the p95 target response time is above this many seconds."
  type        = number
  default     = 1
}

variable "oncall_github_repo" {
  description = "Public repository whose recent commits and deploy runs the responder reads (unauthenticated, read-only)."
  type        = string
  default     = "L0nelyG0d/collab-editor"
}

variable "oncall_gemini_model" {
  description = "Gemini model for the AI summary; used only when the secret has gemini_api_key."
  type        = string
  default     = "gemini-flash-latest"
}

variable "oncall_loki_url" {
  description = "Grafana Cloud Loki URL (https://logs-prod-….grafana.net) the responder reads app error logs from (#118). Empty: no log evidence."
  type        = string
  default     = ""
}

variable "oncall_loki_user" {
  description = "Grafana Cloud Loki user (numeric instance ID) for the responder's read-only token. Not a secret."
  type        = string
  default     = ""
}

locals {
  oncall_name = "${local.name}-oncall"
  # SecureString created by the owner (_docs/alerts.md), not by Terraform, so the
  # read-only Grafana token never enters the Terraform state.
  oncall_loki_token_parameter = "/${var.project}-${var.environment}/oncall/loki-read-token"
  alb_dimensions = {
    LoadBalancer = aws_lb.main.arn_suffix
  }
  target_group_dimensions = {
    LoadBalancer = aws_lb.main.arn_suffix
    TargetGroup  = aws_lb_target_group.nginx.arn_suffix
  }
}

resource "aws_sns_topic" "alerts" {
  # Not encrypted with the AWS-managed SNS key: CloudWatch alarms cannot
  # publish to a topic encrypted with aws/sns. Alarm messages hold no secrets.
  name = "${local.name}-alerts"
}

resource "aws_secretsmanager_secret" "oncall" {
  name                    = "${var.project}-${var.environment}/oncall"
  description             = "On-call: JSON {\"telegram_bot_token\", \"telegram_chat_id\", optional \"gemini_api_key\"}. Value set out of band, see _docs/alerts.md."
  recovery_window_in_days = 7
}

data "archive_file" "oncall" {
  type        = "zip"
  source_dir  = "${path.module}/../../lambda/oncall/src"
  output_path = "${path.module}/.terraform/build/oncall.zip"
  excludes    = ["__pycache__"]
  # Same zip hash on every machine, whatever the local umask.
  output_file_mode = "0666"
}

resource "aws_cloudwatch_log_group" "oncall" {
  name              = "/aws/lambda/${local.oncall_name}"
  retention_in_days = 14
}

resource "aws_iam_role" "oncall" {
  name = local.oncall_name
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "lambda.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy" "oncall" {
  name = "${local.oncall_name}-minimal"
  role = aws_iam_role.oncall.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid      = "OwnLogs"
        Effect   = "Allow"
        Action   = ["logs:CreateLogStream", "logs:PutLogEvents"]
        Resource = "${aws_cloudwatch_log_group.oncall.arn}:*"
      },
      {
        Sid      = "ReadAlertSecret"
        Effect   = "Allow"
        Action   = "secretsmanager:GetSecretValue"
        Resource = aws_secretsmanager_secret.oncall.arn
      },
      {
        # Read-only: GetMetricData has no resource-level permissions, hence "*".
        Sid      = "ReadMetricsForDiagnosis"
        Effect   = "Allow"
        Action   = "cloudwatch:GetMetricData"
        Resource = "*"
      },
      {
        # The read-only Grafana token for app log evidence (#118). The parameter uses
        # the AWS-managed aws/ssm key, whose key policy already lets account principals
        # decrypt through SSM, so no kms:Decrypt grant is needed.
        Sid      = "ReadLokiToken"
        Effect   = "Allow"
        Action   = "ssm:GetParameter"
        Resource = "arn:${data.aws_partition.current.partition}:ssm:${var.aws_region}:${data.aws_caller_identity.current.account_id}:parameter${local.oncall_loki_token_parameter}"
      },
    ]
  })
}

# timeout: the page needs at most ~35 s (secret read 2 × 8 s, 3 Telegram attempts);
# the handler starts the diagnosis only with 85 s left (evidence + Gemini ≤ 63 s, reply ≤ 22 s).
resource "aws_lambda_function" "oncall" {
  function_name    = local.oncall_name
  description      = "Posts CloudWatch alarms for ${local.name} to Telegram with a read-only diagnosis"
  role             = aws_iam_role.oncall.arn
  runtime          = "python3.13"
  handler          = "handler.handler"
  filename         = data.archive_file.oncall.output_path
  source_code_hash = data.archive_file.oncall.output_base64sha256
  timeout          = 120
  memory_size      = 128

  environment {
    variables = {
      SECRET_ID              = aws_secretsmanager_secret.oncall.arn
      ENVIRONMENT            = var.environment
      ALB_DIMENSION          = aws_lb.main.arn_suffix
      TARGET_GROUP_DIMENSION = aws_lb_target_group.nginx.arn_suffix
      GITHUB_REPO            = var.oncall_github_repo
      GEMINI_MODEL           = var.oncall_gemini_model
      LOKI_URL               = var.oncall_loki_url
      LOKI_USER              = var.oncall_loki_user
      LOKI_TOKEN_PARAMETER   = local.oncall_loki_token_parameter
    }
  }

  depends_on = [aws_cloudwatch_log_group.oncall, aws_iam_role_policy.oncall]
}

resource "aws_lambda_permission" "oncall_from_sns" {
  statement_id  = "AllowAlertsTopic"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.oncall.function_name
  principal     = "sns.amazonaws.com"
  source_arn    = aws_sns_topic.alerts.arn
}

resource "aws_sns_topic_subscription" "oncall" {
  topic_arn = aws_sns_topic.alerts.arn
  protocol  = "lambda"
  endpoint  = aws_lambda_function.oncall.arn

  depends_on = [aws_lambda_permission.oncall_from_sns]
}

# 1. Production down. The ALB health check (/healthz every 15 s, 3 failures)
# goes through Traefik to the prod pods, so no healthy target means users get
# 502/503. Missing data counts as down: it also means the target group is gone.
resource "aws_cloudwatch_metric_alarm" "prod_down" {
  alarm_name          = "${local.name}-down"
  alarm_description   = "Production is down: the load balancer has no healthy target (/healthz fails)."
  namespace           = "AWS/ApplicationELB"
  metric_name         = "HealthyHostCount"
  dimensions          = local.target_group_dimensions
  statistic           = "Minimum"
  period              = 60
  evaluation_periods  = 1
  datapoints_to_alarm = 1
  comparison_operator = "LessThanThreshold"
  threshold           = 1
  treat_missing_data  = "breaching"
  alarm_actions       = [aws_sns_topic.alerts.arn]
  ok_actions          = [aws_sns_topic.alerts.arn]
}

# 2. Elevated 5xx: errors from the app (target 5xx) and from the ALB itself
# (502/503/504 when targets fail) as a share of all requests.
resource "aws_cloudwatch_metric_alarm" "prod_5xx_rate" {
  alarm_name          = "${local.name}-5xx-rate"
  alarm_description   = "More than ${var.alert_5xx_percent}% of production requests failed with 5xx in 2 of 3 minutes."
  evaluation_periods  = 3
  datapoints_to_alarm = 2
  comparison_operator = "GreaterThanThreshold"
  threshold           = var.alert_5xx_percent
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.alerts.arn]
  ok_actions          = [aws_sns_topic.alerts.arn]

  metric_query {
    id          = "rate"
    label       = "5xx share of requests (%)"
    expression  = "IF(requests >= ${var.alert_min_requests_per_minute}, 100 * (FILL(target5xx, 0) + FILL(elb5xx, 0)) / requests, 0)"
    return_data = true
  }

  metric_query {
    id = "requests"
    metric {
      namespace   = "AWS/ApplicationELB"
      metric_name = "RequestCount"
      dimensions  = local.alb_dimensions
      period      = 60
      stat        = "Sum"
    }
  }

  metric_query {
    id = "target5xx"
    metric {
      namespace   = "AWS/ApplicationELB"
      metric_name = "HTTPCode_Target_5XX_Count"
      dimensions  = local.alb_dimensions
      period      = 60
      stat        = "Sum"
    }
  }

  metric_query {
    id = "elb5xx"
    metric {
      namespace   = "AWS/ApplicationELB"
      metric_name = "HTTPCode_ELB_5XX_Count"
      dimensions  = local.alb_dimensions
      period      = 60
      stat        = "Sum"
    }
  }
}

# 3. Latency SLO. TargetResponseTime for a WebSocket is the time to the 101
# upgrade response, not the connection's lifetime, so open editor sessions do
# not inflate it.
resource "aws_cloudwatch_metric_alarm" "prod_latency_p95" {
  alarm_name          = "${local.name}-latency-p95"
  alarm_description   = "Production p95 response time above ${var.alert_latency_p95_seconds}s in 3 of 5 minutes (latency SLO)."
  namespace           = "AWS/ApplicationELB"
  metric_name         = "TargetResponseTime"
  dimensions          = local.alb_dimensions
  extended_statistic  = "p95"
  period              = 60
  evaluation_periods  = 5
  datapoints_to_alarm = 3
  comparison_operator = "GreaterThanThreshold"
  threshold           = var.alert_latency_p95_seconds
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.alerts.arn]
  ok_actions          = [aws_sns_topic.alerts.arn]
}

output "alerts_topic_arn" { value = aws_sns_topic.alerts.arn }
output "oncall_secret_name" { value = aws_secretsmanager_secret.oncall.name }
output "oncall_function_name" { value = aws_lambda_function.oncall.function_name }

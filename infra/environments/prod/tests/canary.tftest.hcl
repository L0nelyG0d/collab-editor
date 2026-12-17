# Offline check of the production canary (#369). Every provider is mocked: no
# AWS call, no credentials, nothing is created.
#   terraform -chdir=infra/environments/prod init -backend=false
#   terraform -chdir=infra/environments/prod test -filter=tests/canary.tftest.hcl

mock_provider "aws" {
  override_data {
    target = data.aws_availability_zones.available
    values = { names = ["ap-southeast-2a", "ap-southeast-2b", "ap-southeast-2c"] }
  }
  override_data {
    target = data.aws_caller_identity.current
    values = { account_id = "111122223333" }
  }
  override_data {
    target = data.aws_partition.current
    values = { partition = "aws" }
  }
}
mock_provider "random" {}
mock_provider "archive" {}
mock_provider "tls" {
  override_data {
    target = data.tls_certificate.github
    values = { certificates = [{ sha1_fingerprint = "0000000000000000000000000000000000000000" }] }
  }
}

override_resource {
  target          = aws_acm_certificate.app
  override_during = plan
  values = {
    arn = "arn:aws:acm:ap-southeast-2:111122223333:certificate/mock"
    domain_validation_options = [
      for domain in ["collabeditor.com", "*.collabeditor.com"] : {
        domain_name           = domain
        resource_record_name  = "_mock.collabeditor.com."
        resource_record_type  = "CNAME"
        resource_record_value = "_mock.acm-validations.aws."
      }
    ]
  }
}

override_resource {
  target          = aws_sns_topic.alerts
  override_during = plan
  values          = { arn = "arn:aws:sns:ap-southeast-2:111122223333:alerts" }
}

override_resource {
  target          = aws_cloudwatch_log_group.canary
  override_during = plan
  values          = { arn = "arn:aws:logs:ap-southeast-2:111122223333:log-group:/aws/lambda/collab-editor-prod-canary" }
}

run "canary_pages_through_the_alerts_topic" {
  command = plan

  assert {
    condition     = aws_lambda_function.canary[0].environment[0].variables["PROBE_URL"] == "https://collabeditor.com/healthz"
    error_message = "The canary probes the public address, as users reach it."
  }

  assert {
    condition     = aws_cloudwatch_event_rule.canary[0].schedule_expression == "rate(1 minute)"
    error_message = "One invocation a minute; each makes four probes."
  }

  # The alarm must read exactly the metric the Lambda writes.
  assert {
    condition = (
      aws_cloudwatch_metric_alarm.prod_canary_down[0].namespace == aws_lambda_function.canary[0].environment[0].variables["METRIC_NAMESPACE"]
      && aws_cloudwatch_metric_alarm.prod_canary_down[0].dimensions["Environment"] == aws_lambda_function.canary[0].environment[0].variables["ENVIRONMENT"]
      && strcontains(file("${path.module}/../../lambda/canary/src/canary.py"), "METRIC_NAME = \"${aws_cloudwatch_metric_alarm.prod_canary_down[0].metric_name}\"")
    )
    error_message = "The alarm's namespace, dimension and metric name match what the Lambda publishes."
  }

  assert {
    condition = (
      aws_cloudwatch_metric_alarm.prod_canary_down[0].period == 30
      && aws_cloudwatch_metric_alarm.prod_canary_down[0].evaluation_periods == 2
      && aws_cloudwatch_metric_alarm.prod_canary_down[0].datapoints_to_alarm == 2
      && aws_cloudwatch_metric_alarm.prod_canary_down[0].statistic == "Minimum"
    )
    error_message = "Two bad 30 s periods in a row: under 2 minutes to the phone, and one short gap pages nobody."
  }

  assert {
    condition = (
      aws_cloudwatch_metric_alarm.prod_canary_down[0].alarm_actions == toset([aws_sns_topic.alerts.arn])
      && aws_cloudwatch_metric_alarm.prod_canary_down[0].ok_actions == toset([aws_sns_topic.alerts.arn])
    )
    error_message = "Alarm and recovery both go to the on-call topic."
  }

  assert {
    condition = (
      aws_cloudwatch_metric_alarm.prod_canary_silent[0].treat_missing_data == "breaching"
      && aws_cloudwatch_metric_alarm.prod_canary_silent[0].statistic == "SampleCount"
      && aws_cloudwatch_metric_alarm.prod_canary_silent[0].metric_name == aws_cloudwatch_metric_alarm.prod_canary_down[0].metric_name
      && aws_cloudwatch_metric_alarm.prod_canary_silent[0].namespace == aws_cloudwatch_metric_alarm.prod_canary_down[0].namespace
      && aws_cloudwatch_metric_alarm.prod_canary_silent[0].dimensions == aws_cloudwatch_metric_alarm.prod_canary_down[0].dimensions
      && aws_cloudwatch_metric_alarm.prod_canary_silent[0].alarm_actions == toset([aws_sns_topic.alerts.arn])
      && endswith(aws_cloudwatch_metric_alarm.prod_canary_silent[0].alarm_name, "-canary-silent")
    )
    error_message = "A canary that publishes nothing pages as -canary-silent."
  }

  # diagnose.py recognises the alarm by this suffix.
  assert {
    condition     = endswith(aws_cloudwatch_metric_alarm.prod_canary_down[0].alarm_name, "-canary-down")
    error_message = "The on-call diagnosis depends on the -canary-down suffix."
  }

  assert {
    condition = alltrue([for s in jsondecode(aws_iam_role_policy.canary[0].policy).Statement :
      s.Action != "cloudwatch:PutMetricData" || try(s.Condition.StringEquals["cloudwatch:namespace"], "") == "CollabEditor/Canary"
    ]) && length(jsondecode(aws_iam_role_policy.canary[0].policy).Statement) == 2
    error_message = "The role may write its own logs and its own metric namespace, nothing else."
  }
}

run "no_canary_without_a_domain" {
  command = plan

  variables {
    domain_name = null
  }

  assert {
    condition     = length(aws_lambda_function.canary) == 0 && length(aws_cloudwatch_metric_alarm.prod_canary_down) == 0 && length(aws_cloudwatch_metric_alarm.prod_canary_silent) == 0
    error_message = "Without a public domain there is nothing to probe."
  }
}

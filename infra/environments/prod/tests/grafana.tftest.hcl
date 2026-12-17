# Offline check of the Grafana Cloud metrics user (#381). Every provider is
# mocked: no AWS call, no credentials, nothing is created.
#   terraform -chdir=infra/environments/prod init -backend=false
#   terraform -chdir=infra/environments/prod test -filter=tests/grafana.tftest.hcl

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

run "metrics_user_can_only_read_metrics" {
  command = plan

  assert {
    condition = jsondecode(aws_iam_user_policy.grafana_metrics.policy).Statement[0] == {
      Sid       = "ReadMetrics"
      Effect    = "Allow"
      Action    = ["cloudwatch:GetMetricData", "cloudwatch:ListMetrics", "ec2:DescribeRegions"]
      Resource  = "*"
      Condition = { StringEquals = { "aws:RequestedRegion" = "ap-southeast-2" } }
    }
    error_message = "The Grafana user has a long-lived key: it may only read metrics, in one region."
  }

  assert {
    condition = jsondecode(aws_iam_user_policy.grafana_metrics.policy).Statement[1] == {
      Sid       = "DenyEverythingElse"
      Effect    = "Deny"
      NotAction = ["cloudwatch:GetMetricData", "cloudwatch:ListMetrics", "ec2:DescribeRegions"]
      Resource  = "*"
    }
    error_message = "Without the Deny, resource policies of this account (SNS) give the Grafana key more rights."
  }

  assert {
    condition     = length(jsondecode(aws_iam_user_policy.grafana_metrics.policy).Statement) == 2
    error_message = "The Grafana user's policy has an unexpected statement."
  }
}

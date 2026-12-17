# Offline check of the WAF in front of the load balancer (#345). Every provider is
# mocked: no AWS call, no credentials, nothing is created.
#   terraform -chdir=infra/environments/prod init -backend=false
#   terraform -chdir=infra/environments/prod test -filter=tests/waf.tftest.hcl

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

run "waf_limits_floods_and_only_counts_common_rules" {
  command = plan

  assert {
    condition     = length(aws_wafv2_web_acl.main.default_action[0].allow) == 1
    error_message = "Requests that match no rule must be allowed."
  }

  assert {
    condition = alltrue([
      for r in aws_wafv2_web_acl.main.rule : length(r.action[0].block) == 1 && r.statement[0].rate_based_statement[0].limit == 10000 && r.statement[0].rate_based_statement[0].evaluation_window_sec == 300 && r.statement[0].rate_based_statement[0].aggregate_key_type == "IP"
      if r.name == "rate-per-address"
    ]) && contains([for r in aws_wafv2_web_acl.main.rule : r.name], "rate-per-address")
    error_message = "One address must be blocked only above 10,000 requests in 5 minutes."
  }

  assert {
    condition = alltrue([
      for r in aws_wafv2_web_acl.main.rule : length(r.override_action[0].count) == 1 && length(r.override_action[0].none) == 0
      if r.name == "aws-common"
    ]) && contains([for r in aws_wafv2_web_acl.main.rule : r.name], "aws-common")
    error_message = "The common rule group must only count: its body limit can match a large document."
  }

  assert {
    condition     = length(aws_wafv2_web_acl.main.rule) == 2
    error_message = "A new rule needs its own review and test."
  }
}

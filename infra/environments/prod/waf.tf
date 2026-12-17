# AWS WAF on the public load balancer (#345, §3.6).
# Design, cost and how to turn it off: docs/infra/finops.md, "Edge protection".

resource "aws_wafv2_web_acl" "main" {
  name        = "${local.name}-edge"
  description = "Rate limit per client address; managed common rules in count mode"
  scope       = "REGIONAL"

  default_action {
    allow {}
  }

  # Blocks one address above 10,000 requests in 5 minutes. High on purpose: a
  # whole classroom or office can share one public address, and Traefik already
  # limits each address to 50 requests a second per replica.
  rule {
    name     = "rate-per-address"
    priority = 1

    action {
      block {}
    }

    statement {
      rate_based_statement {
        limit                 = 10000
        evaluation_window_sec = 300
        aggregate_key_type    = "IP"
      }
    }

    visibility_config {
      cloudwatch_metrics_enabled = true
      metric_name                = "rate-per-address"
      sampled_requests_enabled   = true
    }
  }

  # Count only: the group's 8 KB body limit can match a large document. Check
  # the matches on real traffic before switching count to none.
  rule {
    name     = "aws-common"
    priority = 2

    override_action {
      count {}
    }

    statement {
      managed_rule_group_statement {
        vendor_name = "AWS"
        name        = "AWSManagedRulesCommonRuleSet"
      }
    }

    visibility_config {
      cloudwatch_metrics_enabled = true
      metric_name                = "aws-common"
      sampled_requests_enabled   = true
    }
  }

  visibility_config {
    cloudwatch_metrics_enabled = true
    metric_name                = "${local.name}-edge"
    sampled_requests_enabled   = true
  }
}

resource "aws_wafv2_web_acl_association" "alb" {
  resource_arn = aws_lb.main.arn
  web_acl_arn  = aws_wafv2_web_acl.main.arn
}

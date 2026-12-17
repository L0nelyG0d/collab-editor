# Offline check of the database parameters for the load tiers (#190, owner
# decision: option A, db.t4g.micro). Every provider is mocked: no AWS call, no
# credentials, nothing is created.
#   terraform -chdir=infra/environments/prod init -backend=false
#   terraform -chdir=infra/environments/prod test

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

  mock_data "aws_eks_addon_version" {
    defaults = { version = "v1.0.0-eksbuild.1" }
  }

  # The provider checks that these references are ARNs.
  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::111122223333:role/mock" }
  }
  mock_resource "aws_sns_topic" {
    defaults = { arn = "arn:aws:sns:ap-southeast-2:111122223333:mock" }
  }
  mock_resource "aws_wafv2_web_acl" {
    defaults = { arn = "arn:aws:wafv2:ap-southeast-2:111122223333:regional/webacl/mock/00000000-0000-0000-0000-000000000000" }
  }
  mock_resource "aws_lb" {
    defaults = { arn = "arn:aws:elasticloadbalancing:ap-southeast-2:111122223333:loadbalancer/app/mock/0123" }
  }
  mock_resource "aws_lb_target_group" {
    defaults = { arn = "arn:aws:elasticloadbalancing:ap-southeast-2:111122223333:targetgroup/mock/0123" }
  }
  mock_resource "aws_eks_cluster" {
    defaults = {
      name = "collab-editor-prod"
      arn  = "arn:aws:eks:ap-southeast-2:111122223333:cluster/collab-editor-prod"
    }
  }
  mock_resource "aws_eks_node_group" {
    defaults = {
      arn = "arn:aws:eks:ap-southeast-2:111122223333:nodegroup/collab-editor-prod/primary/0123"
      resources = [{
        autoscaling_groups              = [{ name = "eks-primary-0123" }]
        remote_access_security_group_id = ""
      }]
    }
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

# No certificate, DNS records or HTTPS listener here (#289, tested by
# test_subdomains.py): the validation records are keyed by values ACM computes,
# which a mocked apply cannot give consistently, and none of them touches the
# database.
variables {
  domain_name = null
}

run "micro_instance_with_slow_query_log_and_pg_stat_statements" {
  command = apply

  assert {
    condition     = aws_db_instance.main.instance_class == "db.t4g.micro"
    error_message = "#190 option A: the instance stays db.t4g.micro."
  }

  assert {
    condition     = aws_db_instance.main.parameter_group_name == aws_db_parameter_group.main.name
    error_message = "The instance uses the custom parameter group."
  }

  assert {
    condition     = aws_db_parameter_group.main.family == "postgres${aws_db_instance.main.engine_version}"
    error_message = "The parameter group family matches the engine's major version."
  }

  assert {
    condition = anytrue([for p in aws_db_parameter_group.main.parameter :
    p.name == "log_min_duration_statement" && p.value == "250" && p.apply_method == "immediate"])
    error_message = "Statements slower than 250 ms are logged, without a reboot."
  }

  assert {
    condition = anytrue([for p in aws_db_parameter_group.main.parameter :
    p.name == "log_parameter_max_length" && p.value == "0"])
    error_message = "Slow-statement log lines must not carry parameter values (document content, password hashes)."
  }

  assert {
    condition = anytrue([for p in aws_db_parameter_group.main.parameter :
    p.name == "shared_preload_libraries" && contains(split(",", p.value), "pg_stat_statements") && p.apply_method == "pending-reboot"])
    error_message = "pg_stat_statements is preloaded (a static parameter: pending-reboot)."
  }

  assert {
    condition     = length([for p in aws_db_parameter_group.main.parameter : p if p.name == "max_connections"]) == 0
    error_message = "max_connections keeps the class default (#190 scope: only if the default does not cover PgBouncer + LISTEN + headroom)."
  }

  assert {
    condition     = aws_db_instance.main.apply_immediately == false
    error_message = "apply_immediately stays false: RDS attaches the group at once anyway, and true would also apply every other pending modification of the shared instance (#350)."
  }
}

# The fallback if RDS refuses log_parameter_max_length (#350): the slow log is
# off, never on without the parameter (bound values would reach the logs).
run "slow_query_log_off_is_the_fallback" {
  command = plan

  variables {
    db_slow_query_log      = false
    db_log_min_duration_ms = 500
  }

  assert {
    condition = anytrue([for p in aws_db_parameter_group.main.parameter :
    p.name == "log_min_duration_statement" && p.value == "-1"])
    error_message = "Without log_parameter_max_length the slow-statement log is off (-1)."
  }

  assert {
    condition     = length([for p in aws_db_parameter_group.main.parameter : p if p.name == "log_parameter_max_length"]) == 0
    error_message = "The fallback drops log_parameter_max_length (the parameter RDS refused)."
  }

  assert {
    condition = anytrue([for p in aws_db_parameter_group.main.parameter :
    p.name == "shared_preload_libraries" && contains(split(",", p.value), "pg_stat_statements")])
    error_message = "pg_stat_statements stays preloaded in the fallback."
  }

  assert {
    condition     = aws_db_instance.main.apply_immediately == false
    error_message = "apply_immediately stays false in the fallback too."
  }
}

run "log_threshold_is_a_variable" {
  command = plan

  variables {
    db_log_min_duration_ms = 500
  }

  assert {
    condition = anytrue([for p in aws_db_parameter_group.main.parameter :
    p.name == "log_min_duration_statement" && p.value == "500"])
    error_message = "db_log_min_duration_ms sets log_min_duration_statement."
  }

  assert {
    condition = anytrue([for p in aws_db_parameter_group.main.parameter :
    p.name == "log_parameter_max_length" && p.value == "0"])
    error_message = "With the slow log on, its lines still carry no parameter values."
  }
}

run "log_threshold_below_100_ms_refused" {
  command = plan

  variables {
    db_log_min_duration_ms = 10
  }

  expect_failures = [var.db_log_min_duration_ms]
}

# #360: the revert. parameter_group_name is optional+computed in
# hashicorp/aws 6.75.0, so removing the argument keeps the custom group in
# state and plans no change. The revert sets the default group explicitly
# (db_custom_parameter_group = false); the custom group stays defined, so the
# apply never tries to destroy a group the instance still uses. It runs after
# the apply above, as the owner's revert runs on an instance that has the group.
run "revert_sets_the_default_parameter_group" {
  command = plan

  variables {
    db_custom_parameter_group = false
  }

  assert {
    condition     = aws_db_instance.main.parameter_group_name == "default.postgres${aws_db_instance.main.engine_version}"
    error_message = "The revert plans parameter_group_name = default.postgres16 explicitly (removing the argument keeps the custom group, #360)."
  }

  assert {
    condition     = aws_db_parameter_group.main.family == "postgres16"
    error_message = "The custom group stays defined during the revert; it is removed by a later apply once detached (#360)."
  }

  assert {
    condition     = aws_db_instance.main.apply_immediately == false
    error_message = "apply_immediately stays false in the revert too."
  }
}

# Offline check that Terraform leaves the node count to the Cluster Autoscaler
# after the node group exists (#188, #253). Every provider is mocked: no AWS
# call, no credentials, nothing is created. The first run "applies" with mocked
# values to get a state; the second plans against that state.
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
# node group.
variables {
  domain_name = null
}

run "node_group_created_with_one_node" {
  command = apply

  assert {
    condition     = aws_eks_node_group.main.scaling_config[0].desired_size == 1
    error_message = "The node group is created with node_desired_size (1)."
  }
}

# A later apply with another node_desired_size must not plan a change of
# desired_size (lifecycle.ignore_changes in main.tf): it would reset a
# scaled-out group and terminate nodes without a drain.
run "desired_size_left_to_the_autoscaler_after_creation" {
  command = plan

  variables {
    node_desired_size = 2
  }

  assert {
    condition     = aws_eks_node_group.main.scaling_config[0].desired_size == 1
    error_message = "After creation Terraform must keep the node group's desired_size (ignore_changes), not reset it to node_desired_size (#253)."
  }

  assert {
    condition     = aws_eks_node_group.main.scaling_config[0].max_size == 2 && aws_eks_node_group.main.scaling_config[0].min_size == 1
    error_message = "min_size and max_size stay under Terraform's control."
  }
}

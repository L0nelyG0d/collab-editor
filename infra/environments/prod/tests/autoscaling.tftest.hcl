# Offline checks of the node autoscaling configuration (#188). Every provider
# is mocked: no AWS call, no credentials, nothing is created.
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
}

mock_provider "random" {}
mock_provider "archive" {}
mock_provider "tls" {
  override_data {
    target = data.tls_certificate.github
    values = { certificates = [{ sha1_fingerprint = "0000000000000000000000000000000000000000" }] }
  }
}

# Since #289 the certificate's validation records are keyed by what ACM
# returns; give the mocked certificate ACM's two options for the apex and the
# wildcard (one shared CNAME) so the plan knows the keys.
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

# Plan only, with the values the checks need known at plan time.
override_resource {
  target          = aws_eks_cluster.main
  override_during = plan
  values = {
    name = "collab-editor-prod"
    arn  = "arn:aws:eks:ap-southeast-2:111122223333:cluster/collab-editor-prod"
  }
}

override_resource {
  target          = aws_eks_node_group.main
  override_during = plan
  values = {
    arn = "arn:aws:eks:ap-southeast-2:111122223333:nodegroup/collab-editor-prod/primary/0123"
    resources = [{
      autoscaling_groups              = [{ name = "eks-primary-0123" }]
      remote_access_security_group_id = ""
    }]
  }
}

run "defaults_idle_one_node_cap_two" {
  command = plan

  assert {
    condition = (
      aws_eks_node_group.main.scaling_config[0].min_size == 1 &&
      aws_eks_node_group.main.scaling_config[0].desired_size == 1 &&
      aws_eks_node_group.main.scaling_config[0].max_size == 2
    )
    error_message = "Defaults must be min 1, desired 1, max 2."
  }

  assert {
    condition     = jsondecode(aws_eks_addon.vpc_cni.configuration_values).env.ENABLE_PREFIX_DELEGATION == "true"
    error_message = "The managed VPC CNI must enable prefix delegation by default."
  }

  assert {
    condition     = aws_eks_addon.metrics_server.addon_name == "metrics-server" && aws_eks_addon.pod_identity_agent.addon_name == "eks-pod-identity-agent"
    error_message = "metrics-server and the Pod Identity agent must be EKS add-ons."
  }

  # #317: the add-on's own default is 2; the node sizing in _docs/deploy.md
  # counts one.
  assert {
    condition     = try(jsondecode(aws_eks_addon.metrics_server.configuration_values).replicas, null) == 1
    error_message = "metrics-server must run 1 replica (#317)."
  }

  assert {
    condition = (
      aws_eks_pod_identity_association.cluster_autoscaler.namespace == "kube-system" &&
      aws_eks_pod_identity_association.cluster_autoscaler.service_account == "cluster-autoscaler"
    )
    error_message = "The autoscaler's ServiceAccount must get the autoscaler role through Pod Identity."
  }
}

# #252: removing the vpc-cni add-on from Terraform (a revert of #188, or a
# destroy) must leave the aws-node DaemonSet running. Without preserve, EKS
# deletes the add-on's Kubernetes objects and every node loses pod networking.
run "vpc_cni_removal_keeps_aws_node" {
  command = plan

  assert {
    condition     = aws_eks_addon.vpc_cni.preserve == true
    error_message = "aws_eks_addon.vpc_cni must set preserve = true, or removing it deletes aws-node on every node (#252)."
  }

  assert {
    condition = (
      aws_eks_addon.vpc_cni.resolve_conflicts_on_create == "OVERWRITE" &&
      aws_eks_addon.vpc_cni.resolve_conflicts_on_update == "OVERWRITE"
    )
    error_message = "vpc-cni must adopt the existing aws-node on create and apply Terraform's settings on update (OVERWRITE), so the prefix delegation rollback always takes effect."
  }
}

# #254: each public /24 keeps its upper /25 free of single addresses, so
# prefix delegation finds whole /28 blocks; created before the add-on.
run "prefix_room_in_each_public_subnet" {
  command = plan

  assert {
    condition = (
      length(aws_ec2_subnet_cidr_reservation.prefix) == length(aws_subnet.public) &&
      alltrue([for r in aws_ec2_subnet_cidr_reservation.prefix : r.reservation_type == "prefix"])
    )
    error_message = "Each public subnet needs one subnet CIDR reservation of type prefix (#254)."
  }

  assert {
    condition     = [for r in aws_ec2_subnet_cidr_reservation.prefix : r.cidr_block] == ["10.42.0.128/25", "10.42.1.128/25"]
    error_message = "The reservations cover the upper /25 of 10.42.0.0/24 and 10.42.1.0/24 (#254)."
  }
}

run "write_actions_reach_only_this_node_group" {
  command = plan

  assert {
    condition = alltrue([
      for s in jsondecode(aws_iam_role_policy.cluster_autoscaler.policy).Statement :
      s.Resource == "arn:aws:autoscaling:ap-southeast-2:111122223333:autoScalingGroup:*:autoScalingGroupName/eks-primary-0123"
      if length(setintersection(toset(flatten([s.Action])), toset(["autoscaling:SetDesiredCapacity", "autoscaling:TerminateInstanceInAutoScalingGroup"]))) > 0
    ])
    error_message = "SetDesiredCapacity and TerminateInstanceInAutoScalingGroup must be limited to this node group's Auto Scaling group ARN."
  }

  assert {
    condition = alltrue([
      for s in jsondecode(aws_iam_role_policy.cluster_autoscaler.policy).Statement :
      try(s.Condition.StringEquals["aws:ResourceTag/eks:nodegroup-name"], "") == "primary" &&
      try(s.Condition.StringEquals["aws:ResourceTag/eks:cluster-name"], "") == "collab-editor-prod"
      if contains(flatten([s.Action]), "autoscaling:SetDesiredCapacity")
    ])
    error_message = "The write actions must carry a condition on this node group's ASG tags."
  }

  assert {
    condition = alltrue([
      for s in jsondecode(aws_iam_role_policy.cluster_autoscaler.policy).Statement :
      alltrue([for a in flatten([s.Action]) : can(regex("^(autoscaling|ec2|eks):(Describe|Get)", a))])
      if s.Resource == "*"
    ])
    error_message = "Statements on Resource \"*\" may only hold Describe/Get actions."
  }

  assert {
    condition = length([
      for s in jsondecode(aws_iam_role_policy.cluster_autoscaler.policy).Statement : s
      if anytrue([for a in flatten([s.Action]) : can(regex("\\*", a))])
    ]) == 0
    error_message = "No wildcard actions."
  }

  # #253: the cap holds only while the role cannot change the Auto Scaling
  # group (UpdateAutoScalingGroup raises MaxSize; CreateOrUpdateTags,
  # launch templates, RunInstances or PassRole reach further). Pin the exact
  # set of actions that are not Describe/Get.
  assert {
    condition = join(",", sort(distinct(flatten([
      for s in jsondecode(aws_iam_role_policy.cluster_autoscaler.policy).Statement : [
        for a in flatten([s.Action]) : a if !can(regex("^(autoscaling|ec2|eks):(Describe|Get)", a))
      ]
    ])))) == "autoscaling:SetDesiredCapacity,autoscaling:TerminateInstanceInAutoScalingGroup"
    error_message = "The only write actions may be autoscaling:SetDesiredCapacity and autoscaling:TerminateInstanceInAutoScalingGroup (#253)."
  }

  assert {
    condition = alltrue([
      for s in jsondecode(aws_iam_role_policy.cluster_autoscaler.policy).Statement :
      s.Effect == "Allow" && can(s.Action) && can(s.Resource) && !can(s.NotAction) && !can(s.NotResource)
    ])
    error_message = "Every statement must be a plain Allow of Action on Resource (no NotAction or NotResource, which grant everything else)."
  }

  assert {
    condition = (
      jsondecode(aws_iam_role.cluster_autoscaler.assume_role_policy).Statement[0].Principal.Service == "pods.eks.amazonaws.com" &&
      jsondecode(aws_iam_role.cluster_autoscaler.assume_role_policy).Statement[0].Condition.StringEquals["aws:RequestTag/kubernetes-namespace"] == "kube-system" &&
      jsondecode(aws_iam_role.cluster_autoscaler.assume_role_policy).Statement[0].Condition.StringEquals["aws:RequestTag/kubernetes-service-account"] == "cluster-autoscaler" &&
      jsondecode(aws_iam_role.cluster_autoscaler.assume_role_policy).Statement[0].Condition.StringEquals["aws:RequestTag/eks-cluster-arn"] == "arn:aws:eks:ap-southeast-2:111122223333:cluster/collab-editor-prod"
    )
    error_message = "Only the cluster-autoscaler ServiceAccount of this cluster may assume the role."
  }
}

run "owner_cap_for_load_tiers" {
  command = plan

  variables {
    node_max_size = 4
  }

  assert {
    condition     = aws_eks_node_group.main.scaling_config[0].max_size == 4 && aws_eks_node_group.main.scaling_config[0].min_size == 1
    error_message = "node_max_size must set the Auto Scaling group's MaxSize."
  }
}

run "prefix_delegation_can_be_turned_off" {
  command = plan

  variables {
    vpc_cni_prefix_delegation = false
  }

  assert {
    condition     = jsondecode(aws_eks_addon.vpc_cni.configuration_values).env.ENABLE_PREFIX_DELEGATION == "false"
    error_message = "vpc_cni_prefix_delegation = false must turn prefix delegation off (rollback)."
  }
}

run "cap_above_six_is_refused" {
  command = plan
  variables {
    node_max_size = 7
  }
  expect_failures = [var.node_max_size]
}

run "cap_below_min_is_refused" {
  command = plan
  variables {
    node_min_size     = 2
    node_desired_size = 2
    node_max_size     = 1
  }
  expect_failures = [var.node_max_size]
}

run "zero_nodes_is_refused" {
  command = plan
  variables {
    node_min_size     = 0
    node_desired_size = 0
  }
  expect_failures = [var.node_min_size]
}

run "desired_above_cap_is_refused" {
  command = plan
  variables {
    node_desired_size = 3
  }
  expect_failures = [var.node_desired_size]
}

# deploy/k8s/cluster-autoscaler.yaml must follow the cluster: same Kubernetes
# minor, this cluster's discovery tag, and the ServiceAccount the Pod Identity
# association names.
run "autoscaler_manifest_matches_the_cluster" {
  command = plan

  assert {
    condition     = strcontains(file("${path.module}/../../../deploy/k8s/cluster-autoscaler.yaml"), "registry.k8s.io/autoscaling/cluster-autoscaler:v${var.kubernetes_version}.")
    error_message = "The Cluster Autoscaler image minor must equal var.kubernetes_version."
  }

  assert {
    condition     = strcontains(file("${path.module}/../../../deploy/k8s/cluster-autoscaler.yaml"), "--node-group-auto-discovery=asg:tag=k8s.io/cluster-autoscaler/enabled,k8s.io/cluster-autoscaler/${var.project}-${var.environment}\n")
    error_message = "The auto-discovery tag must name this cluster."
  }

  assert {
    condition = alltrue([
      for d in split("\n---\n", file("${path.module}/../../../deploy/k8s/cluster-autoscaler.yaml")) :
      yamldecode(d).metadata.namespace == "kube-system"
      if can(yamldecode(d).kind) && contains(["ServiceAccount", "Deployment", "Role", "RoleBinding"], try(yamldecode(d).kind, ""))
    ])
    error_message = "The autoscaler's namespaced objects must be in kube-system."
  }

  assert {
    condition = anytrue([
      for d in split("\n---\n", file("${path.module}/../../../deploy/k8s/cluster-autoscaler.yaml")) :
      yamldecode(d).spec.template.spec.serviceAccountName == aws_eks_pod_identity_association.cluster_autoscaler.service_account
      if try(yamldecode(d).kind, "") == "Deployment"
    ])
    error_message = "The Deployment must run as the ServiceAccount of the Pod Identity association."
  }

  # #321: the 1.37 autoscaler waits for these caches before it does anything.
  # Read only: exactly one rule for the API group, with these verbs.
  assert {
    condition = jsonencode([
      for r in flatten([
        for d in split("\n---\n", file("${path.module}/../../../deploy/k8s/cluster-autoscaler.yaml")) :
        yamldecode(d).rules if try(yamldecode(d).kind, "") == "ClusterRole"
      ]) : [sort(r.resources), sort(r.verbs)] if contains(r.apiGroups, "resource.k8s.io")
    ]) == jsonencode([[["deviceclasses", "resourceclaims", "resourceslices"], ["get", "list", "watch"]]])
    error_message = "The autoscaler's ClusterRole must allow get, list and watch on deviceclasses, resourceclaims and resourceslices (#321)."
  }
}

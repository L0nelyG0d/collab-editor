# Node autoscaling (#188, plan #176 section 6): the node group grows from
# node_min_size to node_max_size when pods are Pending and shrinks back when
# nodes are idle.
#
# - vpc-cni as a managed add-on with prefix delegation: more than 11 pods per
#   t3.small (#127).
# - A subnet CIDR reservation per public subnet keeps room for its /28
#   prefixes (#254).
# - metrics-server as an EKS add-on: CPU and memory for `kubectl top` and the
#   HPA (#189).
# - eks-pod-identity-agent: hands the Cluster Autoscaler its IAM role.
# - The Cluster Autoscaler itself runs from deploy/k8s/cluster-autoscaler.yaml
#   (owner step `kubectl apply`, _docs/deploy.md "Node autoscaling").
#
# EKS add-ons and the reservations are free; the add-ons' pods use node capacity. All three install from
# the version EKS marks as default for the cluster's Kubernetes version.

locals {
  # Must match deploy/k8s/cluster-autoscaler.yaml.
  cluster_autoscaler_namespace       = "kube-system"
  cluster_autoscaler_service_account = "cluster-autoscaler"
  node_group_asg_name                = aws_eks_node_group.main.resources[0].autoscaling_groups[0].name
}

data "aws_eks_addon_version" "default" {
  for_each = toset(["vpc-cni", "eks-pod-identity-agent", "metrics-server"])

  addon_name         = each.key
  kubernetes_version = aws_eks_cluster.main.version
}

# Room for prefixes (#254). With prefix delegation each node takes whole,
# aligned /28 blocks from its subnet. The public /24s also hold the ALB, the
# EKS control-plane interfaces and every node's own address, and one single
# address inside a /28 makes that block unusable for a prefix. A reservation of
# type "prefix" over the upper /25 of each subnet keeps single addresses out of
# it: 8 blocks (7 usable, AWS keeps the subnet's last address), enough for the
# 2-3 prefixes per node (WARM_PREFIX_TARGET = 1) of up to 3 nodes per subnet.
# Addresses already in it stay until released and are not handed out again;
# the lower /25 (124 usable addresses) takes every single address. Free.
resource "aws_ec2_subnet_cidr_reservation" "prefix" {
  count = length(aws_subnet.public)

  subnet_id        = aws_subnet.public[count.index].id
  cidr_block       = cidrsubnet(aws_subnet.public[count.index].cidr_block, 1, 1)
  reservation_type = "prefix"
  description      = "VPC CNI prefix delegation (#188, #254)"
}

# Takes over the aws-node DaemonSet that EKS installed with the cluster
# (OVERWRITE on create replaces its settings with these). aws-node restarts
# once, one node at a time; running pods keep their addresses. It keeps using
# the node role's AmazonEKS_CNI_Policy (main.tf).
#
# OVERWRITE on update: Terraform's settings always win over a hand edit of
# aws-node, so the rollback -var vpc_cni_prefix_delegation=false takes effect.
# preserve (#252): when this resource is removed (a revert of #188, a destroy)
# EKS stops managing the add-on but leaves aws-node running. Without it EKS
# deletes aws-node and every node loses pod networking. Terraform reads
# preserve from the state on delete, so it must be applied before any removal.
resource "aws_eks_addon" "vpc_cni" {
  cluster_name                = aws_eks_cluster.main.name
  addon_name                  = "vpc-cni"
  addon_version               = data.aws_eks_addon_version.default["vpc-cni"].version
  resolve_conflicts_on_create = "OVERWRITE"
  resolve_conflicts_on_update = "OVERWRITE"
  preserve                    = true

  configuration_values = jsonencode({
    env = {
      ENABLE_PREFIX_DELEGATION = tostring(var.vpc_cni_prefix_delegation)
      # One spare /28 per node: a new pod starts without an EC2 API call,
      # and a node holds about 2-3 prefixes instead of a warm ENI.
      WARM_PREFIX_TARGET = "1"
    }
  })

  depends_on = [aws_ec2_subnet_cidr_reservation.prefix]
}

resource "aws_eks_addon" "pod_identity_agent" {
  cluster_name                = aws_eks_cluster.main.name
  addon_name                  = "eks-pod-identity-agent"
  addon_version               = data.aws_eks_addon_version.default["eks-pod-identity-agent"].version
  resolve_conflicts_on_create = "OVERWRITE"
  resolve_conflicts_on_update = "OVERWRITE"

  depends_on = [aws_eks_node_group.main]
}

resource "aws_eks_addon" "metrics_server" {
  cluster_name                = aws_eks_cluster.main.name
  addon_name                  = "metrics-server"
  addon_version               = data.aws_eks_addon_version.default["metrics-server"].version
  resolve_conflicts_on_create = "OVERWRITE"
  resolve_conflicts_on_update = "OVERWRITE"

  # The add-on's default is 2 replicas (#317). One is enough here: the second
  # would take 200Mi and a pod slot on the only node, and idle would need a
  # second node.
  configuration_values = jsonencode({ replicas = 1 })

  depends_on = [aws_eks_node_group.main]
}

# Only the cluster-autoscaler ServiceAccount in kube-system of this cluster
# can assume the role (Pod Identity session tags).
resource "aws_iam_role" "cluster_autoscaler" {
  name = "${local.name}-cluster-autoscaler"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "PodIdentityClusterAutoscaler"
      Effect    = "Allow"
      Principal = { Service = "pods.eks.amazonaws.com" }
      Action    = ["sts:AssumeRole", "sts:TagSession"]
      Condition = {
        StringEquals = {
          "aws:RequestTag/eks-cluster-arn"            = aws_eks_cluster.main.arn
          "aws:RequestTag/kubernetes-namespace"       = local.cluster_autoscaler_namespace
          "aws:RequestTag/kubernetes-service-account" = local.cluster_autoscaler_service_account
        }
      }
    }]
  })
}

# Least privilege: the two write actions reach only this node group's Auto
# Scaling group, by its ARN and by the tags EKS puts on it. Any other Auto
# Scaling group in the account, even one tagged for the autoscaler, is denied.
# The Describe calls cannot be limited to a resource in IAM and change nothing.
resource "aws_iam_role_policy" "cluster_autoscaler" {
  name = "cluster-autoscaler"
  role = aws_iam_role.cluster_autoscaler.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid    = "ScaleThisNodeGroupOnly"
        Effect = "Allow"
        Action = [
          "autoscaling:SetDesiredCapacity",
          "autoscaling:TerminateInstanceInAutoScalingGroup",
        ]
        Resource = "arn:${data.aws_partition.current.partition}:autoscaling:${var.aws_region}:${data.aws_caller_identity.current.account_id}:autoScalingGroup:*:autoScalingGroupName/${local.node_group_asg_name}"
        Condition = {
          StringEquals = {
            "aws:ResourceTag/eks:cluster-name"   = aws_eks_cluster.main.name
            "aws:ResourceTag/eks:nodegroup-name" = aws_eks_node_group.main.node_group_name
          }
        }
      },
      {
        Sid    = "ReadOnly"
        Effect = "Allow"
        Action = [
          "autoscaling:DescribeAutoScalingGroups",
          "autoscaling:DescribeAutoScalingInstances",
          "autoscaling:DescribeLaunchConfigurations",
          "autoscaling:DescribeScalingActivities",
          "autoscaling:DescribeTags",
          "ec2:DescribeImages",
          "ec2:DescribeInstanceTypes",
          "ec2:DescribeLaunchTemplateVersions",
          "ec2:GetInstanceTypesFromInstanceRequirements",
        ]
        Resource = "*"
      },
      {
        # Labels and taints of the managed node group (read-only).
        Sid      = "DescribeThisNodeGroup"
        Effect   = "Allow"
        Action   = ["eks:DescribeNodegroup"]
        Resource = aws_eks_node_group.main.arn
      },
    ]
  })
}

resource "aws_eks_pod_identity_association" "cluster_autoscaler" {
  cluster_name    = aws_eks_cluster.main.name
  namespace       = local.cluster_autoscaler_namespace
  service_account = local.cluster_autoscaler_service_account
  role_arn        = aws_iam_role.cluster_autoscaler.arn

  depends_on = [aws_eks_addon.pod_identity_agent]
}

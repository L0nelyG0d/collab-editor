data "tls_certificate" "github" {
  url = "https://token.actions.githubusercontent.com"
}

resource "aws_iam_openid_connect_provider" "github" {
  url             = "https://token.actions.githubusercontent.com"
  client_id_list  = ["sts.amazonaws.com"]
  thumbprint_list = [data.tls_certificate.github.certificates[0].sha1_fingerprint]
}

# Two roles, so that the approval of the "production" environment is enforced
# by AWS too: a job on main without that environment only gets the dev role.
# The prod role also requires the ref and the workflow (#296): the environment
# is a GitHub setting that can let other branches in, so a job with
# environment "production" from any other branch or workflow file is refused
# by AWS itself. Every condition is an exact match (StringEquals);
# tests/test_github_oidc_trust.py fails if this trust widens.
locals {
  github_trust = {
    for env, claims in {
      dev = {
        sub = "${var.github_oidc_subject_prefix}:ref:refs/heads/main"
      }
      prod = {
        sub              = "${var.github_oidc_subject_prefix}:environment:production"
        ref              = "refs/heads/main"
        job_workflow_ref = "${var.github_repository}/.github/workflows/deploy.yml@refs/heads/main"
      }
      } : env => jsonencode({
        Version = "2012-10-17"
        Statement = [{
          Effect    = "Allow"
          Principal = { Federated = aws_iam_openid_connect_provider.github.arn }
          Action    = "sts:AssumeRoleWithWebIdentity"
          Condition = {
            StringEquals = merge(
              { "token.actions.githubusercontent.com:aud" = "sts.amazonaws.com" },
              { for claim, value in claims : "token.actions.githubusercontent.com:${claim}" => value },
            )
          }
        }]
    })
  }
}

# Production: deploys an image that is already in ECR.
resource "aws_iam_role" "github_deploy" {
  name               = "${local.name}-github-deploy"
  assume_role_policy = local.github_trust["prod"]
}

resource "aws_iam_role_policy" "github_deploy" {
  name = "deploy"
  role = aws_iam_role.github_deploy.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid      = "FindImage"
        Effect   = "Allow"
        Action   = ["ecr:DescribeImages"]
        Resource = aws_ecr_repository.app.arn
      },
      {
        Sid      = "DescribeCluster"
        Effect   = "Allow"
        Action   = ["eks:DescribeCluster"]
        Resource = aws_eks_cluster.main.arn
      },
      {
        Sid      = "ReadRuntimeSecret"
        Effect   = "Allow"
        Action   = ["secretsmanager:GetSecretValue"]
        Resource = aws_secretsmanager_secret.app.arn
      },
    ]
  })
}

# Dev: builds and pushes the image, then deploys it to collab-dev.
resource "aws_iam_role" "github_deploy_dev" {
  name               = "${var.project}-dev-github-deploy"
  assume_role_policy = local.github_trust["dev"]
}

resource "aws_iam_role_policy" "github_deploy_dev" {
  name = "deploy"
  role = aws_iam_role.github_deploy_dev.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid      = "ECRLogin"
        Effect   = "Allow"
        Action   = ["ecr:GetAuthorizationToken"]
        Resource = "*"
      },
      {
        Sid    = "ECRRepository"
        Effect = "Allow"
        Action = [
          "ecr:BatchCheckLayerAvailability",
          # docker push checks the pushed manifest with a HEAD request.
          "ecr:BatchGetImage",
          "ecr:CompleteLayerUpload",
          "ecr:DescribeImages",
          "ecr:GetDownloadUrlForLayer",
          "ecr:InitiateLayerUpload",
          "ecr:PutImage",
          "ecr:UploadLayerPart",
        ]
        Resource = aws_ecr_repository.app.arn
      },
      {
        Sid      = "DescribeCluster"
        Effect   = "Allow"
        Action   = ["eks:DescribeCluster"]
        Resource = aws_eks_cluster.main.arn
      },
      {
        # Encrypted with the AWS managed key aws/ssm, whose own policy lets
        # callers decrypt through SSM.
        Sid      = "ReadDevRuntime"
        Effect   = "Allow"
        Action   = ["ssm:GetParameter"]
        Resource = aws_ssm_parameter.dev_runtime.arn
      },
    ]
  })
}

# CI gets no EKS access policy: its rights come from Kubernetes RBAC bound to
# these groups, one per app namespace (deploy/k8s/deployer-rbac.yaml).
# AmazonEKSAdminPolicy does not cover CRDs such as traefik.io Middleware,
# which the Helm chart creates.
resource "aws_eks_access_entry" "github_deploy" {
  cluster_name      = aws_eks_cluster.main.name
  principal_arn     = aws_iam_role.github_deploy.arn
  type              = "STANDARD"
  kubernetes_groups = ["collab-deployers-prod"]
}

resource "aws_eks_access_entry" "github_deploy_dev" {
  cluster_name      = aws_eks_cluster.main.name
  principal_arn     = aws_iam_role.github_deploy_dev.arn
  type              = "STANDARD"
  kubernetes_groups = ["collab-deployers-dev"]
}

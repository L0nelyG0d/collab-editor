output "ecr_repository_url" { value = aws_ecr_repository.app.repository_url }
output "eks_cluster_name" { value = aws_eks_cluster.main.name }
output "github_deploy_role_arn" { value = aws_iam_role.github_deploy.arn }
output "github_deploy_dev_role_arn" { value = aws_iam_role.github_deploy_dev.arn }
output "runtime_secret_arn" { value = aws_secretsmanager_secret.app.arn }
output "temporary_http_url" { value = "http://${aws_lb.main.dns_name}" }
output "production_url" { value = var.domain_name == null ? null : "https://${var.domain_name}" }

output "rds_endpoint" {
  value     = aws_db_instance.main.endpoint
  sensitive = true
}
output "cluster_autoscaler_role_arn" { value = aws_iam_role.cluster_autoscaler.arn }
output "node_group_asg_name" { value = local.node_group_asg_name }

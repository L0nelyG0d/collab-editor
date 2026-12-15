output "ecr_repository_url" { value = aws_ecr_repository.app.repository_url }
output "eks_cluster_name" { value = aws_eks_cluster.main.name }
output "github_deploy_role_arn" { value = aws_iam_role.github_deploy.arn }
output "github_deploy_dev_role_arn" { value = aws_iam_role.github_deploy_dev.arn }
output "runtime_secret_arn" { value = aws_secretsmanager_secret.app.arn }
output "temporary_http_url" { value = "http://${aws_lb.main.dns_name}" }
output "name_servers" { value = var.hosted_zone_name == null ? null : aws_route53_zone.main[0].name_servers }
output "production_url" { value = var.domain_name == null ? null : "https://${var.domain_name}" }
output "subdomain_urls" { value = var.domain_name == null ? [] : [for s in local.subdomains : "https://${s}.${var.domain_name}"] }

output "rds_endpoint" {
  value     = aws_db_instance.main.endpoint
  sensitive = true
}
output "cluster_autoscaler_role_arn" { value = aws_iam_role.cluster_autoscaler.arn }
output "node_group_asg_name" { value = local.node_group_asg_name }

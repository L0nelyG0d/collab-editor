data "aws_caller_identity" "current" {}
data "aws_partition" "current" {}
data "aws_availability_zones" "available" {
  state = "available"
}

locals {
  name = "${var.project}-${var.environment}"
  azs  = slice(data.aws_availability_zones.available.names, 0, 2)
  # Hostnames under domain_name served by the ALB besides the apex (#289).
  subdomains = ["api", "dev", "obs"]
}

resource "aws_vpc" "main" {
  cidr_block           = "10.42.0.0/16"
  enable_dns_support   = true
  enable_dns_hostnames = true

  tags = { Name = local.name }
}

resource "aws_internet_gateway" "main" {
  vpc_id = aws_vpc.main.id
  tags   = { Name = local.name }
}

# Accepted risk (Semgrep aws-subnet-has-public-ip-address, #62): the EKS nodes run
# in these subnets with no NAT gateway (Free Plan budget), so map_public_ip_on_launch
# gives them the public IPs they need to reach ECR and the AWS APIs. Revisit if a
# NAT gateway or VPC endpoints are added.
resource "aws_subnet" "public" {
  count = 2

  vpc_id                  = aws_vpc.main.id
  availability_zone       = local.azs[count.index]
  cidr_block              = cidrsubnet(aws_vpc.main.cidr_block, 8, count.index)
  map_public_ip_on_launch = true

  tags = {
    Name                                  = "${local.name}-public-${count.index + 1}"
    "kubernetes.io/role/elb"              = "1"
    "kubernetes.io/cluster/${local.name}" = "shared"
  }
}

resource "aws_subnet" "database" {
  count = 2

  vpc_id            = aws_vpc.main.id
  availability_zone = local.azs[count.index]
  cidr_block        = cidrsubnet(aws_vpc.main.cidr_block, 8, count.index + 10)

  tags = { Name = "${local.name}-db-${count.index + 1}" }
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.main.id

  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.main.id
  }

  tags = { Name = "${local.name}-public" }
}

resource "aws_route_table_association" "public" {
  count = 2

  subnet_id      = aws_subnet.public[count.index].id
  route_table_id = aws_route_table.public.id
}

resource "aws_ecr_repository" "app" {
  name                 = var.project
  image_tag_mutability = "IMMUTABLE"
  force_delete         = false

  image_scanning_configuration {
    scan_on_push = true
  }
}

resource "aws_ecr_lifecycle_policy" "app" {
  repository = aws_ecr_repository.app.name
  policy = jsonencode({
    rules = [{
      rulePriority = 1
      description  = "Keep the 20 newest immutable images"
      selection = {
        tagStatus   = "any"
        countType   = "imageCountMoreThan"
        countNumber = 20
      }
      action = { type = "expire" }
    }]
  })
}

resource "aws_iam_role" "eks_cluster" {
  name = "${local.name}-eks-cluster"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "eks.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy_attachment" "eks_cluster" {
  role       = aws_iam_role.eks_cluster.name
  policy_arn = "arn:${data.aws_partition.current.partition}:iam::aws:policy/AmazonEKSClusterPolicy"
}

resource "aws_cloudwatch_log_group" "eks" {
  # EKS writes here; created first so retention applies instead of "never expire".
  name              = "/aws/eks/${local.name}/cluster"
  retention_in_days = 7
}

resource "aws_eks_cluster" "main" {
  name     = local.name
  role_arn = aws_iam_role.eks_cluster.arn
  version  = var.kubernetes_version

  access_config {
    authentication_mode                         = "API_AND_CONFIG_MAP"
    bootstrap_cluster_creator_admin_permissions = true
  }

  vpc_config {
    subnet_ids              = aws_subnet.public[*].id
    endpoint_private_access = true
    endpoint_public_access  = true
    public_access_cidrs     = ["0.0.0.0/0"]
  }

  # Only authenticator logs: api/audit logs are verbose and cost credits.
  enabled_cluster_log_types = ["authenticator"]
  depends_on = [
    aws_iam_role_policy_attachment.eks_cluster,
    aws_cloudwatch_log_group.eks,
  ]
}

resource "aws_iam_role" "eks_node" {
  name = "${local.name}-eks-node"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy_attachment" "node_worker" {
  role       = aws_iam_role.eks_node.name
  policy_arn = "arn:${data.aws_partition.current.partition}:iam::aws:policy/AmazonEKSWorkerNodePolicy"
}

resource "aws_iam_role_policy_attachment" "node_ecr" {
  role       = aws_iam_role.eks_node.name
  policy_arn = "arn:${data.aws_partition.current.partition}:iam::aws:policy/AmazonEC2ContainerRegistryPullOnly"
}

resource "aws_iam_role_policy_attachment" "node_cni" {
  role       = aws_iam_role.eks_node.name
  policy_arn = "arn:${data.aws_partition.current.partition}:iam::aws:policy/AmazonEKS_CNI_Policy"
}

resource "aws_eks_node_group" "main" {
  cluster_name    = aws_eks_cluster.main.name
  node_group_name = "primary"
  node_role_arn   = aws_iam_role.eks_node.arn
  subnet_ids      = aws_subnet.public[*].id
  instance_types  = [var.node_instance_type]
  capacity_type   = "ON_DEMAND"
  disk_size       = 20

  # Bounds for the Cluster Autoscaler (autoscaling.tf, #188). These change in
  # place (UpdateNodegroupConfig): no node is replaced. The managed node group
  # tags its Auto Scaling group with k8s.io/cluster-autoscaler/enabled and
  # k8s.io/cluster-autoscaler/<cluster>, which the autoscaler discovers.
  scaling_config {
    desired_size = var.node_desired_size
    min_size     = var.node_min_size
    max_size     = var.node_max_size
  }

  update_config {
    max_unavailable = 1
  }

  # The autoscaler owns the node count after creation; without this every
  # apply would reset a scaled-out group to node_desired_size.
  lifecycle {
    ignore_changes = [scaling_config[0].desired_size]
  }

  # The managed VPC CNI (prefix delegation) comes first, so that nodes of a
  # newly created group get the higher max pods from the start.
  depends_on = [
    aws_iam_role_policy_attachment.node_worker,
    aws_iam_role_policy_attachment.node_ecr,
    aws_iam_role_policy_attachment.node_cni,
    aws_eks_addon.vpc_cni,
  ]
}

resource "aws_db_subnet_group" "main" {
  name       = local.name
  subnet_ids = aws_subnet.database[*].id
}

resource "aws_security_group" "database" {
  name        = "${local.name}-database"
  description = "PostgreSQL only from EKS nodes"
  vpc_id      = aws_vpc.main.id

  ingress {
    description     = "PostgreSQL from EKS cluster security group"
    from_port       = 5432
    to_port         = 5432
    protocol        = "tcp"
    security_groups = [aws_eks_cluster.main.vpc_config[0].cluster_security_group_id]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

resource "random_password" "database" {
  length  = 32
  special = false
}

resource "random_password" "jwt" {
  length  = 48
  special = false
}

resource "random_id" "final_snapshot" {
  byte_length = 4
}

resource "aws_cloudwatch_log_group" "rds_postgresql" {
  name              = "/aws/rds/instance/${local.name}/postgresql"
  retention_in_days = 7
}

# Database parameters for the load tiers (#190). The owner chose option A:
# the class stays db.t4g.micro, and REPORT.md shows the tier where it breaks
# and why. For that the database logs every statement slower than
# db_log_min_duration_ms (to the CloudWatch log group above) without its
# parameter values, which can hold document content or password hashes, and
# loads pg_stat_statements (run CREATE EXTENSION once, _docs/deploy.md).
# The slow-statement log exists only together with log_parameter_max_length =
# 0: db_slow_query_log = false (the fallback if RDS refuses that parameter)
# turns the log off (-1) instead of logging bound values (#350).
# max_connections keeps the class default (about 80-110 on 1 GiB), which
# covers PgBouncer's 40 + 10 server connections, one LISTEN connection per
# pod and admin headroom (#176, #186). The family follows engine_version.
resource "aws_db_parameter_group" "main" {
  name_prefix = "${local.name}-pg16-"
  family      = "postgres16"
  description = "collab-editor ${var.environment}: slow-query log, pg_stat_statements (#190)"

  parameter {
    name         = "log_min_duration_statement"
    value        = var.db_slow_query_log ? tostring(var.db_log_min_duration_ms) : "-1"
    apply_method = "immediate"
  }

  dynamic "parameter" {
    for_each = var.db_slow_query_log ? [1] : []
    content {
      name         = "log_parameter_max_length"
      value        = "0"
      apply_method = "immediate"
    }
  }

  # Static: takes effect after a reboot. pg_stat_statements is the RDS
  # default for this family; it is set here so that the group says so.
  parameter {
    name         = "shared_preload_libraries"
    value        = "pg_stat_statements"
    apply_method = "pending-reboot"
  }

  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_db_instance" "main" {
  identifier = local.name

  engine                 = "postgres"
  engine_version         = "16"
  instance_class         = var.db_instance_class
  allocated_storage      = 20
  max_allocated_storage  = 50
  storage_type           = "gp3"
  storage_encrypted      = true
  db_name                = "collab"
  username               = "collab"
  password               = random_password.database.result
  port                   = 5432
  publicly_accessible    = false
  multi_az               = false
  db_subnet_group_name   = aws_db_subnet_group.main.name
  vpc_security_group_ids = [aws_security_group.database.id]
  # RDS attaches a new group at once, whatever apply_immediately says; its
  # parameters take effect only at a manual reboot (never in the maintenance
  # window). So apply_immediately stays false: true would also apply every
  # other pending modification of the instance prod and dev share (#350,
  # _docs/deploy.md "Database parameters").
  # Revert (#360): db_custom_parameter_group = false sets the RDS default group
  # explicitly. Removing this argument is no revert: it is optional+computed,
  # so the custom group would stay attached and the plan would show no change.
  parameter_group_name = var.db_custom_parameter_group ? aws_db_parameter_group.main.name : "default.postgres16"

  enabled_cloudwatch_logs_exports = ["postgresql"]

  # Free plan rejects longer retention (FreeTierRestrictionError). 1 day still
  # takes an automated backup every day; longer retention needs the Paid plan.
  backup_retention_period    = 1
  backup_window              = "15:00-16:00"
  maintenance_window         = "sun:16:30-sun:17:30"
  auto_minor_version_upgrade = true
  deletion_protection        = true
  skip_final_snapshot        = false
  final_snapshot_identifier  = "${local.name}-final-${random_id.final_snapshot.hex}"
  apply_immediately          = false

  depends_on = [aws_cloudwatch_log_group.rds_postgresql]
}

resource "aws_secretsmanager_secret" "app" {
  name                    = "${local.name}/runtime"
  recovery_window_in_days = 7
}

resource "aws_secretsmanager_secret_version" "app" {
  secret_id = aws_secretsmanager_secret.app.id
  secret_string = jsonencode({
    DATABASE_URL = "postgres://collab:${urlencode(random_password.database.result)}@${aws_db_instance.main.address}:5432/collab?sslmode=require"
    JWT_SECRET   = random_password.jwt.result
  })
}

# Dev runs on the same RDS instance with its own database and login
# (scripts/setup-dev-db.sh creates them). A standard SSM parameter is free; a
# second Secrets Manager secret is not.
resource "random_password" "database_dev" {
  length  = 32
  special = false
}

resource "random_password" "jwt_dev" {
  length  = 48
  special = false
}

resource "aws_ssm_parameter" "dev_runtime" {
  name = "/${var.project}/dev/runtime"
  type = "SecureString"
  tier = "Standard"
  value = jsonencode({
    DATABASE_URL = "postgres://collab_dev:${random_password.database_dev.result}@${aws_db_instance.main.address}:5432/collab_dev?sslmode=require"
    JWT_SECRET   = random_password.jwt_dev.result
  })
}

resource "aws_security_group" "alb" {
  name        = "${local.name}-alb"
  description = "Public HTTP and HTTPS"
  vpc_id      = aws_vpc.main.id

  ingress {
    from_port   = 80
    to_port     = 80
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  ingress {
    from_port   = 443
    to_port     = 443
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

resource "aws_vpc_security_group_ingress_rule" "nginx_from_alb" {
  security_group_id            = aws_eks_cluster.main.vpc_config[0].cluster_security_group_id
  referenced_security_group_id = aws_security_group.alb.id
  from_port                    = 30080
  to_port                      = 30080
  ip_protocol                  = "tcp"
}

resource "aws_lb" "main" {
  name               = substr(local.name, 0, 32)
  load_balancer_type = "application"
  internal           = false
  security_groups    = [aws_security_group.alb.id]
  subnets            = aws_subnet.public[*].id

  enable_deletion_protection = true
  drop_invalid_header_fields = true
  # Collaborative editing keeps WebSockets open; the 60 s default would cut idle ones.
  idle_timeout = 3600
}

resource "aws_lb_target_group" "nginx" {
  name        = substr("${local.name}-nginx", 0, 32)
  port        = 30080
  protocol    = "HTTP"
  target_type = "instance"
  vpc_id      = aws_vpc.main.id

  health_check {
    enabled             = true
    path                = "/healthz"
    matcher             = "200"
    healthy_threshold   = 2
    unhealthy_threshold = 3
    interval            = 15
    timeout             = 5
  }
}

resource "aws_autoscaling_attachment" "nginx" {
  autoscaling_group_name = aws_eks_node_group.main.resources[0].autoscaling_groups[0].name
  lb_target_group_arn    = aws_lb_target_group.nginx.arn
}

# Accepted risk until #11 (Semgrep insecure-load-balancer-tls-version, #62): with
# no domain_name this listener serves the app over plain HTTP (testing only, P-03);
# with a domain it only redirects to the TLS 1.3/1.2 HTTPS listener below.
resource "aws_lb_listener" "http" {
  load_balancer_arn = aws_lb.main.arn
  port              = 80
  protocol          = "HTTP"

  dynamic "default_action" {
    for_each = var.domain_name == null ? [1] : []
    content {
      type             = "forward"
      target_group_arn = aws_lb_target_group.nginx.arn
    }
  }

  dynamic "default_action" {
    for_each = var.domain_name == null ? [] : [1]
    content {
      type = "redirect"
      redirect {
        port        = "443"
        protocol    = "HTTPS"
        status_code = "HTTP_301"
      }
    }
  }
}

# Public DNS for the registered domain (#11). The registrar (Porkbun) delegates
# to the name_servers output. Kept on purpose: deleting the zone would break the
# delegation, and a new zone gets new name servers.
resource "aws_route53_zone" "main" {
  count = var.hosted_zone_name == null ? 0 : 1

  name    = var.hosted_zone_name
  comment = "collab-editor public DNS (#11)"

  lifecycle { prevent_destroy = true }
}

# One certificate for the apex and every subdomain (#289): api., dev. and obs.
# share it on the HTTPS listener. Created in the console (ACM RequestCertificate
# fails from the CLI credentials, P-03) and imported; see _docs/deploy.md,
# "Domain and HTTPS", for the import. A change of domain_name or of the SANs
# replaces it, and that create fails from the CLI too.
resource "aws_acm_certificate" "app" {
  count = var.domain_name == null ? 0 : 1

  domain_name               = var.domain_name
  subject_alternative_names = ["*.${var.domain_name}"]
  validation_method         = "DNS"

  lifecycle { create_before_destroy = true }
}

locals {
  # ACM gives example.com and *.example.com the same validation CNAME, and two
  # records with one name would collide in Route 53. Group the options by
  # domain without "*." so the pair becomes one record, keyed by the apex as
  # before (no state move for the existing record).
  certificate_validation = var.domain_name == null ? {} : {
    for domain, options in {
      for option in aws_acm_certificate.app[0].domain_validation_options :
      trimprefix(option.domain_name, "*.") => {
        name   = option.resource_record_name
        record = option.resource_record_value
        type   = option.resource_record_type
      }...
    } : domain => options
  }
}

resource "aws_route53_record" "certificate" {
  for_each = local.certificate_validation

  zone_id = aws_route53_zone.main[0].zone_id
  name    = each.value[0].name
  type    = each.value[0].type
  ttl     = 60
  records = [each.value[0].record]

  lifecycle {
    precondition {
      condition     = length(distinct(each.value)) == 1
      error_message = "ACM gave ${each.key} and *.${each.key} different validation records; key the records by name instead."
    }
  }
}

resource "aws_acm_certificate_validation" "app" {
  count = var.domain_name == null ? 0 : 1

  certificate_arn         = aws_acm_certificate.app[0].arn
  validation_record_fqdns = [for record in aws_route53_record.certificate : record.fqdn]
}

resource "aws_lb_listener" "https" {
  count = var.domain_name == null ? 0 : 1

  load_balancer_arn = aws_lb.main.arn
  port              = 443
  protocol          = "HTTPS"
  ssl_policy        = "ELBSecurityPolicy-TLS13-1-2-2021-06"
  certificate_arn   = aws_acm_certificate_validation.app[0].certificate_arn

  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.nginx.arn
  }
}

resource "aws_route53_record" "app" {
  count = var.domain_name == null ? 0 : 1

  zone_id = aws_route53_zone.main[0].zone_id
  name    = var.domain_name
  type    = "A"

  alias {
    name                   = aws_lb.main.dns_name
    zone_id                = aws_lb.main.zone_id
    evaluate_target_health = true
  }
}

# api., dev. and obs. on the same ALB and the wildcard certificate (#289).
# Traefik routes them by Host: api. to the prod release with the apex, dev. to
# the collab-dev release, obs. to a redirect to the RED dashboard (Helm chart).
resource "aws_route53_record" "subdomain" {
  for_each = var.domain_name == null ? toset([]) : toset(local.subdomains)

  zone_id = aws_route53_zone.main[0].zone_id
  name    = "${each.key}.${var.domain_name}"
  type    = "A"

  alias {
    name                   = aws_lb.main.dns_name
    zone_id                = aws_lb.main.zone_id
    evaluate_target_health = true
  }
}


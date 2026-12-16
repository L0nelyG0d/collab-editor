variable "aws_profile" {
  type    = string
  default = "collab"
}

variable "aws_region" {
  type    = string
  default = "ap-southeast-2"

  validation {
    condition     = var.aws_region == "ap-southeast-2"
    error_message = "Issue #11 is approved only for ap-southeast-2."
  }
}

variable "project" {
  type    = string
  default = "collab-editor"
}

variable "environment" {
  type    = string
  default = "prod"
}

variable "kubernetes_version" {
  description = "A version currently in EKS standard support."
  type        = string
  default     = "1.37"
}

variable "node_instance_type" {
  type    = string
  default = "t3.small"
}

# Node group bounds (#188). The Cluster Autoscaler moves the node count between
# node_min_size and node_max_size; Terraform sets node_desired_size only when
# the node group is created and ignores it afterwards. Each node above one
# costs about $0.034/hour (t3.small $0.0264 + public IPv4 $0.005 + 20 GiB gp3,
# ap-southeast-2 on-demand), about $25/month for a node left running. The cap
# is an owner decision (#176): 2 keeps the worst case at +$25/month; the
# 50K-100K load tiers need 4 (_docs/deploy.md "Node autoscaling").
variable "node_min_size" {
  description = "Nodes kept at idle."
  type        = number
  default     = 1

  validation {
    condition     = var.node_min_size >= 1 && floor(var.node_min_size) == var.node_min_size
    error_message = "node_min_size must be a whole number of at least 1: the ALB target group needs a node."
  }
}

variable "node_desired_size" {
  description = "Nodes at creation only; the Cluster Autoscaler owns the count afterwards."
  type        = number
  default     = 1

  validation {
    condition     = var.node_desired_size >= var.node_min_size && var.node_desired_size <= var.node_max_size
    error_message = "node_desired_size must be between node_min_size and node_max_size."
  }
}

variable "node_max_size" {
  description = "Hard cap on nodes (the Auto Scaling group's MaxSize). Owner decision; see the cost note above."
  type        = number
  default     = 2

  validation {
    condition     = var.node_max_size >= var.node_min_size && var.node_max_size <= 6 && floor(var.node_max_size) == var.node_max_size
    error_message = "node_max_size must be a whole number from node_min_size to 6 (6 nodes left running is about $125/month above idle)."
  }
}

# VPC CNI prefix delegation (#188, #127): each ENI slot gets a /28 (16 IPs)
# instead of one IP, so a t3.small is no longer capped at 11 pods; memory is
# then the limit. A node picks it up only when it is (re)created.
variable "vpc_cni_prefix_delegation" {
  type    = bool
  default = true
}

# #190, option A (owner decision 2026-12-16): the load tiers run on
# db.t4g.micro and the report shows where it breaks; no larger class.
variable "db_instance_class" {
  type    = string
  default = "db.t4g.micro"
}

# Statements slower than this many milliseconds are logged (#190).
variable "db_log_min_duration_ms" {
  type    = number
  default = 250

  validation {
    condition     = var.db_log_min_duration_ms >= 100 && floor(var.db_log_min_duration_ms) == var.db_log_min_duration_ms
    error_message = "db_log_min_duration_ms must be a whole number of at least 100 (lower floods the log group and its cost)."
  }
}

# false is the fallback if RDS refuses log_parameter_max_length (#350): the
# slow-statement log is switched off (log_min_duration_statement = -1) rather
# than logging statements with their bound values; pg_stat_statements
# (normalized statements, no values) still answers the load-test questions.
variable "db_slow_query_log" {
  type    = bool
  default = true
}

# false is the revert of #190 (#360): the instance goes back to the RDS default
# group, default.postgres16, set explicitly. parameter_group_name is
# optional+computed in hashicorp/aws 6.75.0, so removing the argument would
# keep the custom group in state and plan no change. The custom group stays
# defined (unattached, no cost) so that this apply never destroys a group the
# instance still uses; a later change removes aws_db_parameter_group.main once
# the instance shows default.postgres16 (_docs/deploy.md "Database parameters").
variable "db_custom_parameter_group" {
  type    = bool
  default = true
}

# GitHub OIDC subject prefix. The repo uses immutable subjects
# (owner@owner_id/repo@repo_id), so a renamed or re-created repository with
# the same name cannot assume the deploy role. Read it with:
#   gh api repos/L0nelyG0d/collab-editor/actions/oidc/customization/sub
variable "github_oidc_subject_prefix" {
  type    = string
  default = "repo:L0nelyG0d@161339364/collab-editor@1485008150"
}

# owner/name of the repository, for the job_workflow_ref claim the prod deploy
# role requires (#296). The claim carries names, not ids: after a rename the
# prod role refuses every job until this is updated.
variable "github_repository" {
  type    = string
  default = "L0nelyG0d/collab-editor"
}

variable "hosted_zone_name" {
  description = "Registered domain whose public Route 53 zone Terraform manages (#11). Set its name servers at the registrar from the name_servers output. Null creates no zone."
  type        = string
  default     = null

  validation {
    condition     = var.hosted_zone_name == null || can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z]{2,63}$", var.hosted_zone_name))
    error_message = "hosted_zone_name must be a lowercase domain such as example.com, without scheme, port or trailing dot."
  }
}

variable "domain_name" {
  description = "Application hostname in hosted_zone_name (.com allowed by the instructor, 2026-12-14). Null plans a temporary HTTP ALB endpoint only. Set it only after the registrar delegates to the zone, or certificate validation waits."
  type        = string
  default     = null

  validation {
    condition     = var.domain_name == null || can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z]{2,63}$", var.domain_name))
    error_message = "Production domain must be a lowercase hostname such as example.com, without scheme, port or trailing dot."
  }

  validation {
    condition = var.domain_name == null || (
      var.hosted_zone_name != null && (
        var.domain_name == coalesce(var.hosted_zone_name, "-") ||
        endswith(coalesce(var.domain_name, "-"), ".${coalesce(var.hosted_zone_name, "-")}")
      )
    )
    error_message = "domain_name needs hosted_zone_name and must be that domain or a name inside it."
  }
}

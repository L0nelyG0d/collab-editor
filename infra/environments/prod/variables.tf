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

variable "db_instance_class" {
  type    = string
  default = "db.t4g.micro"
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

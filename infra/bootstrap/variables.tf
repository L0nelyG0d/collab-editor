variable "aws_profile" {
  description = "Existing local AWS CLI profile used only for bootstrap."
  type        = string
  default     = "collab"
}

variable "aws_region" {
  description = "Approved AWS region."
  type        = string
  default     = "ap-southeast-2"

  validation {
    condition     = var.aws_region == "ap-southeast-2"
    error_message = "Issue #11 is approved only for ap-southeast-2."
  }
}

variable "budget_alert_email" {
  description = "Where budget alerts go. Pass as TF_VAR_budget_alert_email; never commit it."
  type        = string
  sensitive   = true
}

variable "budget_limit_usd" {
  description = "Monthly gross-spend budget; alerts at 25/50/75/90% actual and 100% forecast."
  type        = number
  default     = 100
}

variable "name_prefix" {
  type = string
}

variable "webhook_zip_path" {
  type = string
}

variable "provisioner_zip_path" {
  type = string
}

variable "reaper_zip_path" {
  type = string
}

variable "webhook_secret_param" {
  type = string
}

variable "github_app_id" {
  type = number
}

variable "github_private_key_param" {
  type = string
}

variable "github_api_base_url" {
  type    = string
  default = "https://api.github.com"
}

variable "runner_scope" {
  type    = string
  default = "repo"
}

variable "runner_group_id" {
  type    = number
  default = 1
}

variable "runner_role_arn" {
  type = string
}

variable "runner_role_unique_id" {
  type = string
}

variable "runner_security_group_id" {
  type = string
}

variable "pool_template_ids" {
  type = map(string)
}

variable "pool_instance_types" {
  type    = map(string)
  default = {}
}

variable "allowed_instance_types" {
  type    = list(string)
  default = []
}

variable "launch_template_arns" {
  type = list(string)
}

variable "subnet_ids" {
  type = list(string)
}

variable "max_concurrent_runners" {
  type    = number
  default = 5
}

variable "runner_ttl_minutes" {
  type    = number
  default = 60
}

variable "hard_ttl_minutes" {
  type    = number
  default = 75
}

variable "jit_param_prefix" {
  type    = string
  default = "/runlet/jit"
}

variable "jit_param_max_age_minutes" {
  type    = number
  default = 10
}

variable "kms_key_arn" {
  type    = string
  default = ""
}

variable "capacity_backoff_seconds" {
  type    = number
  default = 30
}

variable "enable_spot" {
  type    = bool
  default = false
}

variable "t_standard_credits" {
  type    = bool
  default = false
}

variable "webhook_reserved_concurrency" {
  type    = number
  default = -1
}

variable "provisioner_reserved_concurrency" {
  type    = number
  default = -1

  validation {
    condition     = var.provisioner_reserved_concurrency == -1 || var.provisioner_reserved_concurrency >= var.provisioner_esm_max_concurrency
    error_message = "provisioner_reserved_concurrency must be -1 (unreserved) or >= provisioner_esm_max_concurrency."
  }
}

variable "reaper_reserved_concurrency" {
  type    = number
  default = -1
}

variable "provisioner_esm_max_concurrency" {
  type    = number
  default = 2

  validation {
    condition     = var.provisioner_esm_max_concurrency >= 2
    error_message = "provisioner_esm_max_concurrency must be >= 2 (AWS SQS ESM minimum)."
  }
}

variable "provisioner_timeout_seconds" {
  type    = number
  default = 30
}

variable "log_retention_days" {
  type    = number
  default = 14
}

variable "tags" {
  type    = map(string)
  default = {}
}

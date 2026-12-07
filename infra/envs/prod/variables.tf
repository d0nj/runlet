variable "aws_region" {
  type    = string
  default = "us-east-1"
}

variable "name_prefix" {
  type    = string
  default = "runlet"
}

variable "vpc_cidr" {
  type    = string
  default = "10.42.0.0/16"
}

variable "az_count" {
  type    = number
  default = 2
}

variable "allow_all_egress" {
  type    = bool
  default = true
}

variable "webhook_secret_param" {
  type    = string
  default = "/runlet/github/webhook-secret"
}

variable "github_app_id" {
  type = number
}

variable "github_private_key_param" {
  type    = string
  default = "/runlet/github/app-private-key"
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

variable "imdsv2_hop_limit" {
  type    = number
  default = 1
}

variable "create_kms_key" {
  type    = bool
  default = false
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
}

variable "reaper_reserved_concurrency" {
  type    = number
  default = -1
}

variable "provisioner_esm_max_concurrency" {
  type    = number
  default = 2
}

variable "log_retention_days" {
  type    = number
  default = 14
}

variable "runner_version" {
  type    = string
  default = "2.338.2"
}

variable "runner_sha256_arm64" {
  type    = string
  default = "670adb2f268fe21dcbb58b3db0e0aa9d5b3bddfe2c651481336e561ff86de945"
}

variable "runner_sha256_x64" {
  type    = string
  default = "baebf204307bac6193480852732f0aba2ae97b6c5597c244f4d5558390147c40"
}

variable "pools" {
  type = map(object({
    instance_type  = string
    arch           = string
    ami_id         = optional(string, "")
    root_volume_gb = optional(number, 30)
  }))

  default = {
    "runlet-ubuntu-24.04" = {
      instance_type  = "t3.medium"
      arch           = "x86_64"
      root_volume_gb = 30
    }
    "runlet-ubuntu-24.04-arm64" = {
      instance_type  = "c7g.medium"
      arch           = "arm64"
      root_volume_gb = 30
    }
  }
}

variable "allowed_instance_types" {
  type = list(string)
  default = [
    "t3.small",
    "t3.medium",
    "t3.large",
    "c7i.large",
    "c7i.xlarge",
    "t4g.small",
    "t4g.medium",
    "t4g.large",
    "c7g.medium",
    "c7g.large",
    "c7g.xlarge",
  ]
}

variable "tags" {
  type    = map(string)
  default = {}
}

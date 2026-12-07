variable "name_prefix" {
  type = string
}

variable "runner_security_group_id" {
  type = string
}

variable "jit_param_prefix" {
  type    = string
  default = "/runlet/jit"
}

variable "runner_ttl_minutes" {
  type    = number
  default = 60
}

variable "imdsv2_hop_limit" {
  type    = number
  default = 1

  validation {
    condition     = var.imdsv2_hop_limit >= 1 && var.imdsv2_hop_limit <= 64
    error_message = "imdsv2_hop_limit must be between 1 and 64."
  }
}

variable "create_kms_key" {
  type    = bool
  default = false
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
    root_volume_gb = optional(number, 20)
  }))

  validation {
    condition     = length(var.pools) > 0 && alltrue([for p in values(var.pools) : contains(["arm64", "x86_64"], p.arch)])
    error_message = "pools must be non-empty and each pool arch must be arm64 or x86_64."
  }
}

variable "tags" {
  type    = map(string)
  default = {}
}

variable "log_retention_days" {
  type    = number
  default = 14
}

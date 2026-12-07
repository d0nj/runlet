locals {
  dist_dir = "${path.module}/../../../dist"
  common_tags = merge(var.tags, {
    Project   = "runlet"
    ManagedBy = "terraform"
  })
}

module "network" {
  source = "../../modules/network"

  name_prefix      = var.name_prefix
  vpc_cidr         = var.vpc_cidr
  az_count         = var.az_count
  allow_all_egress = var.allow_all_egress
  tags             = local.common_tags
}

module "runner" {
  source = "../../modules/runner"

  name_prefix              = var.name_prefix
  runner_security_group_id = module.network.runner_security_group_id
  jit_param_prefix         = var.jit_param_prefix
  runner_ttl_minutes       = var.runner_ttl_minutes
  imdsv2_hop_limit         = var.imdsv2_hop_limit
  create_kms_key           = var.create_kms_key
  runner_version           = var.runner_version
  runner_sha256_arm64      = var.runner_sha256_arm64
  runner_sha256_x64        = var.runner_sha256_x64
  pools                    = var.pools
  log_retention_days       = var.log_retention_days
  tags                     = local.common_tags
}

module "control_plane" {
  source = "../../modules/control_plane"

  name_prefix                      = var.name_prefix
  webhook_zip_path                 = "${local.dist_dir}/webhook.zip"
  provisioner_zip_path             = "${local.dist_dir}/provisioner.zip"
  reaper_zip_path                  = "${local.dist_dir}/reaper.zip"
  webhook_secret_param             = var.webhook_secret_param
  github_app_id                    = var.github_app_id
  github_private_key_param         = var.github_private_key_param
  github_api_base_url              = var.github_api_base_url
  runner_scope                     = var.runner_scope
  runner_group_id                  = var.runner_group_id
  runner_role_arn                  = module.runner.runner_role_arn
  runner_role_unique_id            = module.runner.runner_role_unique_id
  runner_security_group_id         = module.network.runner_security_group_id
  pool_template_ids                = module.runner.pool_template_ids
  pool_instance_types              = module.runner.pool_instance_types
  allowed_instance_types           = var.allowed_instance_types
  launch_template_arns             = module.runner.launch_template_arns
  subnet_ids                       = module.network.subnet_ids
  max_concurrent_runners           = var.max_concurrent_runners
  runner_ttl_minutes               = var.runner_ttl_minutes
  hard_ttl_minutes                 = var.hard_ttl_minutes
  jit_param_prefix                 = var.jit_param_prefix
  kms_key_arn                      = module.runner.kms_key_arn
  enable_spot                      = var.enable_spot
  t_standard_credits               = var.t_standard_credits
  webhook_reserved_concurrency     = var.webhook_reserved_concurrency
  provisioner_reserved_concurrency = var.provisioner_reserved_concurrency
  reaper_reserved_concurrency      = var.reaper_reserved_concurrency
  provisioner_esm_max_concurrency  = var.provisioner_esm_max_concurrency
  log_retention_days               = var.log_retention_days
  tags                             = local.common_tags
}

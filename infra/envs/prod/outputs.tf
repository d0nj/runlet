output "webhook_url" {
  value = module.control_plane.webhook_url
}

output "queue_url" {
  value = module.control_plane.queue_url
}

output "dlq_arn" {
  value = module.control_plane.dlq_arn
}

output "pool_template_ids" {
  value = module.runner.pool_template_ids
}

output "runner_role_arn" {
  value = module.runner.runner_role_arn
}

output "runner_log_group_name" {
  value = module.runner.runner_log_group_name
}

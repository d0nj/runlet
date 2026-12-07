output "pool_template_ids" {
  value = { for k, lt in aws_launch_template.pool : k => lt.id }
}

output "pool_instance_types" {
  value = { for k, p in var.pools : k => p.instance_type }
}

output "launch_template_arns" {
  value = [for lt in aws_launch_template.pool : lt.arn]
}

output "runner_role_arn" {
  value = aws_iam_role.runner.arn
}

output "runner_role_unique_id" {
  value = aws_iam_role.runner.unique_id
}

output "kms_key_arn" {
  value = var.create_kms_key ? aws_kms_key.runlet[0].arn : ""
}

output "runner_log_group_name" {
  value = aws_cloudwatch_log_group.runners.name
}

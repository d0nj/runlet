output "vpc_id" {
  value = aws_vpc.main.id
}

output "subnet_ids" {
  value = aws_subnet.public[*].id
}

output "runner_security_group_id" {
  value = aws_security_group.runner.id
}

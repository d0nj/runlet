data "aws_caller_identity" "current" {}

data "aws_region" "current" {}

data "aws_ssm_parameter" "ubuntu_2404_arm64" {
  name = "/aws/service/canonical/ubuntu/server/24.04/stable/current/arm64/hvm/ebs-gp3/ami-id"
}

data "aws_ssm_parameter" "ubuntu_2404_x64" {
  name = "/aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id"
}

resource "aws_kms_key" "runlet" {
  count = var.create_kms_key ? 1 : 0

  description             = "KMS key for Runlet runner volumes, SSM parameters, and SQS"
  enable_key_rotation     = true
  deletion_window_in_days = 7
  tags                    = var.tags
}

resource "aws_kms_alias" "runlet" {
  count = var.create_kms_key ? 1 : 0

  name          = "alias/${var.name_prefix}"
  target_key_id = aws_kms_key.runlet[0].key_id
}

resource "aws_iam_role" "runner" {
  name = "${var.name_prefix}-runner"

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect    = "Allow"
        Principal = { Service = "ec2.amazonaws.com" }
        Action    = "sts:AssumeRole"
      }
    ]
  })

  tags = var.tags
}

resource "aws_cloudwatch_log_group" "runners" {
  name              = "/runlet/${var.name_prefix}-runners"
  retention_in_days = var.log_retention_days
  tags              = var.tags
}

resource "aws_iam_role_policy" "runner" {
  name = "${var.name_prefix}-runner-policy"
  role = aws_iam_role.runner.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = concat(
      [
        {
          Sid    = "ReadAndConsumeOwnJITConfig"
          Effect = "Allow"
          Action = [
            "ssm:GetParameter",
            "ssm:DeleteParameter"
          ]
          Resource = "arn:aws:ssm:${data.aws_region.current.name}:${data.aws_caller_identity.current.account_id}:parameter${var.jit_param_prefix}/*"
          Condition = {
            StringEquals = {
              "aws:ResourceTag/runlet:owner-userid" = "$${aws:userid}"
            }
          }
        },
        {
          Sid    = "WriteRunnerBootstrapLogs"
          Effect = "Allow"
          Action = [
            "logs:CreateLogStream",
            "logs:PutLogEvents"
          ]
          Resource = "${aws_cloudwatch_log_group.runners.arn}:*"
        }
      ],
      var.create_kms_key ? [
        {
          Sid      = "DecryptOwnJITParameter"
          Effect   = "Allow"
          Action   = ["kms:Decrypt"]
          Resource = [aws_kms_key.runlet[0].arn]
          Condition = {
            StringEquals = {
              "kms:ViaService" = "ssm.${data.aws_region.current.name}.amazonaws.com"
            }
          }
        }
      ] : []
    )
  })
}

resource "aws_iam_instance_profile" "runner" {
  name = "${var.name_prefix}-runner-profile"
  role = aws_iam_role.runner.name
  tags = var.tags
}

resource "aws_launch_template" "pool" {
  for_each = var.pools

  name_prefix                          = "${var.name_prefix}-${each.key}-"
  update_default_version               = true
  image_id                             = each.value.ami_id != "" ? each.value.ami_id : (each.value.arch == "x86_64" ? data.aws_ssm_parameter.ubuntu_2404_x64.value : data.aws_ssm_parameter.ubuntu_2404_arm64.value)
  instance_type                        = each.value.instance_type
  instance_initiated_shutdown_behavior = "terminate"
  vpc_security_group_ids               = [var.runner_security_group_id]

  iam_instance_profile {
    arn = aws_iam_instance_profile.runner.arn
  }

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = var.imdsv2_hop_limit
  }

  block_device_mappings {
    device_name = "/dev/sda1"
    ebs {
      volume_size           = each.value.root_volume_gb
      volume_type           = "gp3"
      encrypted             = true
      kms_key_id            = var.create_kms_key ? aws_kms_key.runlet[0].arn : null
      delete_on_termination = true
    }
  }

  user_data = base64encode(templatefile("${path.module}/../../../scripts/runner-bootstrap.sh", {
    runner_ttl_minutes  = var.runner_ttl_minutes
    jit_param_prefix    = var.jit_param_prefix
    runner_log_group    = aws_cloudwatch_log_group.runners.name
    runner_version      = var.runner_version
    runner_sha256_arm64 = var.runner_sha256_arm64
    runner_sha256_x64   = var.runner_sha256_x64
  }))

  tag_specifications {
    resource_type = "instance"
    tags = merge(var.tags, {
      "runlet:managed" = "true"
      "runlet:pool"    = each.key
    })
  }

  tag_specifications {
    resource_type = "volume"
    tags = merge(var.tags, {
      "runlet:managed" = "true"
      "runlet:pool"    = each.key
    })
  }

  tags = var.tags
}

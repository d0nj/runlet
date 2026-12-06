data "aws_caller_identity" "current" {}

data "aws_region" "current" {}

locals {
  account_id = data.aws_caller_identity.current.account_id
  region     = data.aws_region.current.name

  lambda_assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect    = "Allow"
        Principal = { Service = "lambda.amazonaws.com" }
        Action    = "sts:AssumeRole"
      }
    ]
  })
}

resource "aws_iam_role" "webhook" {
  name               = "${var.name_prefix}-webhook"
  assume_role_policy = local.lambda_assume_role_policy
  tags               = var.tags
}

resource "aws_iam_role_policy" "webhook" {
  name = "${var.name_prefix}-webhook-policy"
  role = aws_iam_role.webhook.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = concat(
      [
        {
          Sid    = "WriteCloudWatchLogs"
          Effect = "Allow"
          Action = [
            "logs:CreateLogStream",
            "logs:PutLogEvents"
          ]
          Resource = "${aws_cloudwatch_log_group.webhook.arn}:*"
        },
        {
          Sid      = "ReadWebhookSecret"
          Effect   = "Allow"
          Action   = ["ssm:GetParameter"]
          Resource = "arn:aws:ssm:${local.region}:${local.account_id}:parameter${var.webhook_secret_param}"
        },
        {
          Sid      = "EnqueueJobs"
          Effect   = "Allow"
          Action   = ["sqs:SendMessage"]
          Resource = aws_sqs_queue.jobs.arn
        }
      ],
      var.kms_key_arn != "" ? [
        {
          Sid    = "DecryptWithCMK"
          Effect = "Allow"
          Action = [
            "kms:Decrypt",
            "kms:GenerateDataKey*"
          ]
          Resource = [var.kms_key_arn]
        }
      ] : []
    )
  })
}

resource "aws_iam_role" "provisioner" {
  name               = "${var.name_prefix}-provisioner"
  assume_role_policy = local.lambda_assume_role_policy
  tags               = var.tags
}

resource "aws_iam_role_policy" "provisioner" {
  name = "${var.name_prefix}-provisioner-policy"
  role = aws_iam_role.provisioner.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = concat(
      [
        {
          Sid    = "WriteCloudWatchLogs"
          Effect = "Allow"
          Action = [
            "logs:CreateLogStream",
            "logs:PutLogEvents"
          ]
          Resource = "${aws_cloudwatch_log_group.provisioner.arn}:*"
        },
        {
          Sid    = "ConsumeJobQueue"
          Effect = "Allow"
          Action = [
            "sqs:ReceiveMessage",
            "sqs:DeleteMessage",
            "sqs:GetQueueAttributes",
            "sqs:ChangeMessageVisibility"
          ]
          Resource = aws_sqs_queue.jobs.arn
        },
        {
          Sid      = "ReadGitHubAppKey"
          Effect   = "Allow"
          Action   = ["ssm:GetParameter"]
          Resource = "arn:aws:ssm:${local.region}:${local.account_id}:parameter${var.github_private_key_param}"
        },
        {
          Sid    = "ManageJITParameters"
          Effect = "Allow"
          Action = [
            "ssm:PutParameter",
            "ssm:AddTagsToResource",
            "ssm:DeleteParameter"
          ]
          Resource = "arn:aws:ssm:${local.region}:${local.account_id}:parameter${var.jit_param_prefix}/*"
        },
        {
          Sid      = "DescribeManagedRunners"
          Effect   = "Allow"
          Action   = ["ec2:DescribeInstances"]
          Resource = "*"
        },
        {
          Sid    = "LaunchTaggedRunnerInstances"
          Effect = "Allow"
          Action = ["ec2:RunInstances"]
          Resource = [
            "arn:aws:ec2:${local.region}:${local.account_id}:instance/*",
            "arn:aws:ec2:${local.region}:${local.account_id}:volume/*"
          ]
          Condition = {
            StringEquals = {
              "aws:RequestTag/runlet:managed" = "true"
            }
          }
        },
        {
          Sid    = "LaunchRunnerDependencies"
          Effect = "Allow"
          Action = ["ec2:RunInstances"]
          Resource = concat(
            var.launch_template_arns,
            [for id in var.subnet_ids : "arn:aws:ec2:${local.region}:${local.account_id}:subnet/${id}"],
            [
              "arn:aws:ec2:${local.region}:${local.account_id}:security-group/${var.runner_security_group_id}",
              "arn:aws:ec2:${local.region}:${local.account_id}:network-interface/*",
              "arn:aws:ec2:${local.region}::image/*",
              "arn:aws:ec2:${local.region}:${local.account_id}:image/*"
            ]
          )
        },
        {
          Sid    = "TagInstancesOnLaunch"
          Effect = "Allow"
          Action = ["ec2:CreateTags"]
          Resource = [
            "arn:aws:ec2:${local.region}:${local.account_id}:instance/*",
            "arn:aws:ec2:${local.region}:${local.account_id}:volume/*"
          ]
          Condition = {
            StringEquals = {
              "ec2:CreateAction" = "RunInstances"
            }
          }
        },
        {
          Sid      = "RollbackTerminateManagedRunners"
          Effect   = "Allow"
          Action   = ["ec2:TerminateInstances"]
          Resource = "arn:aws:ec2:${local.region}:${local.account_id}:instance/*"
          Condition = {
            StringEquals = {
              "ec2:ResourceTag/runlet:managed" = "true"
            }
          }
        },
        {
          Sid      = "PassRunnerRoleToEC2"
          Effect   = "Allow"
          Action   = ["iam:PassRole"]
          Resource = var.runner_role_arn
          Condition = {
            StringEquals = {
              "iam:PassedToService" = "ec2.amazonaws.com"
            }
          }
        }
      ],
      var.kms_key_arn != "" ? [
        {
          Sid    = "UseCMKForRunnerAndSecrets"
          Effect = "Allow"
          Action = [
            "kms:Decrypt",
            "kms:Encrypt",
            "kms:GenerateDataKey*",
            "kms:CreateGrant",
            "kms:DescribeKey"
          ]
          Resource = [var.kms_key_arn]
        }
      ] : []
    )
  })
}

resource "aws_iam_role" "reaper" {
  name               = "${var.name_prefix}-reaper"
  assume_role_policy = local.lambda_assume_role_policy
  tags               = var.tags
}

resource "aws_iam_role_policy" "reaper" {
  name = "${var.name_prefix}-reaper-policy"
  role = aws_iam_role.reaper.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid    = "WriteCloudWatchLogs"
        Effect = "Allow"
        Action = [
          "logs:CreateLogStream",
          "logs:PutLogEvents"
        ]
        Resource = "${aws_cloudwatch_log_group.reaper.arn}:*"
      },
      {
        Sid      = "DescribeManagedRunners"
        Effect   = "Allow"
        Action   = ["ec2:DescribeInstances"]
        Resource = "*"
      },
      {
        Sid      = "TerminateExpiredManagedRunners"
        Effect   = "Allow"
        Action   = ["ec2:TerminateInstances"]
        Resource = "arn:aws:ec2:${local.region}:${local.account_id}:instance/*"
        Condition = {
          StringEquals = {
            "ec2:ResourceTag/runlet:managed" = "true"
          }
        }
      },
      {
        Sid    = "SweepStaleJITParameters"
        Effect = "Allow"
        Action = [
          "ssm:GetParametersByPath",
          "ssm:DeleteParameter"
        ]
        Resource = [
          "arn:aws:ssm:${local.region}:${local.account_id}:parameter${var.jit_param_prefix}",
          "arn:aws:ssm:${local.region}:${local.account_id}:parameter${var.jit_param_prefix}/*"
        ]
      }
    ]
  })
}

resource "aws_iam_role" "scheduler" {
  name = "${var.name_prefix}-scheduler"

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect    = "Allow"
        Principal = { Service = "scheduler.amazonaws.com" }
        Action    = "sts:AssumeRole"
        Condition = {
          StringEquals = {
            "aws:SourceAccount" = local.account_id
          }
          ArnEquals = {
            "aws:SourceArn" = "arn:aws:scheduler:${local.region}:${local.account_id}:schedule-group/default"
          }
        }
      }
    ]
  })

  tags = var.tags
}

resource "aws_iam_role_policy" "scheduler" {
  name = "${var.name_prefix}-scheduler-policy"
  role = aws_iam_role.scheduler.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid      = "InvokeReaperLambda"
        Effect   = "Allow"
        Action   = ["lambda:InvokeFunction"]
        Resource = aws_lambda_function.reaper.arn
      }
    ]
  })
}

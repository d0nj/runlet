locals {
  pool_labels_csv = join(",", keys(var.pool_template_ids))
  pool_templates_csv = join(",", [
    for k, v in var.pool_template_ids : "${k}=${v}"
  ])
  pool_instance_types_csv = join(",", [
    for k, v in var.pool_instance_types : "${k}=${v}"
  ])
  allowed_instance_types_csv = join(",", var.allowed_instance_types)
  subnet_ids_csv             = join(",", var.subnet_ids)
}

resource "aws_sqs_queue" "dlq" {
  name                        = "${var.name_prefix}-jobs-dlq.fifo"
  fifo_queue                  = true
  content_based_deduplication = false
  message_retention_seconds   = 1209600
  sqs_managed_sse_enabled     = var.kms_key_arn == "" ? true : null
  kms_master_key_id           = var.kms_key_arn != "" ? var.kms_key_arn : null
  tags                        = var.tags
}

resource "aws_sqs_queue" "jobs" {
  name                        = "${var.name_prefix}-jobs.fifo"
  fifo_queue                  = true
  content_based_deduplication = false
  deduplication_scope         = "messageGroup"
  fifo_throughput_limit       = "perMessageGroupId"
  visibility_timeout_seconds  = var.provisioner_timeout_seconds * 6
  message_retention_seconds   = 86400
  sqs_managed_sse_enabled     = var.kms_key_arn == "" ? true : null
  kms_master_key_id           = var.kms_key_arn != "" ? var.kms_key_arn : null

  redrive_policy = jsonencode({
    deadLetterTargetArn = aws_sqs_queue.dlq.arn
    maxReceiveCount     = 10
  })

  tags = var.tags
}

resource "aws_cloudwatch_metric_alarm" "dlq_non_empty" {
  alarm_name          = "${var.name_prefix}-dlq-messages"
  comparison_operator = "GreaterThanThreshold"
  evaluation_periods  = 1
  metric_name         = "ApproximateNumberOfMessagesVisible"
  namespace           = "AWS/SQS"
  period              = 60
  statistic           = "Sum"
  threshold           = 0
  treat_missing_data  = "notBreaching"

  dimensions = {
    QueueName = aws_sqs_queue.dlq.name
  }

  tags = var.tags
}

resource "aws_cloudwatch_log_group" "webhook" {
  name              = "/aws/lambda/${var.name_prefix}-webhook"
  retention_in_days = var.log_retention_days
  tags              = var.tags
}

resource "aws_cloudwatch_log_group" "provisioner" {
  name              = "/aws/lambda/${var.name_prefix}-provisioner"
  retention_in_days = var.log_retention_days
  tags              = var.tags
}

resource "aws_cloudwatch_log_group" "reaper" {
  name              = "/aws/lambda/${var.name_prefix}-reaper"
  retention_in_days = var.log_retention_days
  tags              = var.tags
}

resource "aws_cloudwatch_log_group" "api_access" {
  name              = "/aws/apigateway/${var.name_prefix}-webhook"
  retention_in_days = var.log_retention_days
  tags              = var.tags
}

resource "aws_lambda_function" "webhook" {
  function_name                  = "${var.name_prefix}-webhook"
  role                           = aws_iam_role.webhook.arn
  handler                        = "bootstrap"
  runtime                        = "provided.al2023"
  architectures                  = ["arm64"]
  memory_size                    = 256
  timeout                        = 10
  reserved_concurrent_executions = var.webhook_reserved_concurrency
  filename                       = var.webhook_zip_path
  source_code_hash               = filebase64sha256(var.webhook_zip_path)

  environment {
    variables = {
      RUNLET_WEBHOOK_SECRET_PARAM = var.webhook_secret_param
      RUNLET_QUEUE_URL            = aws_sqs_queue.jobs.url
      RUNLET_POOL_LABELS          = local.pool_labels_csv
    }
  }

  depends_on = [aws_cloudwatch_log_group.webhook]
  tags       = var.tags
}

resource "aws_lambda_function" "provisioner" {
  function_name                  = "${var.name_prefix}-provisioner"
  role                           = aws_iam_role.provisioner.arn
  handler                        = "bootstrap"
  runtime                        = "provided.al2023"
  architectures                  = ["arm64"]
  memory_size                    = 256
  timeout                        = var.provisioner_timeout_seconds
  reserved_concurrent_executions = var.provisioner_reserved_concurrency
  filename                       = var.provisioner_zip_path
  source_code_hash               = filebase64sha256(var.provisioner_zip_path)

  environment {
    variables = {
      RUNLET_GITHUB_APP_ID            = tostring(var.github_app_id)
      RUNLET_GITHUB_PRIVATE_KEY_PARAM = var.github_private_key_param
      RUNLET_GITHUB_API_BASE_URL      = var.github_api_base_url
      RUNLET_RUNNER_SCOPE             = var.runner_scope
      RUNLET_RUNNER_GROUP_ID          = tostring(var.runner_group_id)
      RUNLET_RUNNER_ROLE_UNIQUE_ID    = var.runner_role_unique_id
      RUNLET_POOL_TEMPLATES           = local.pool_templates_csv
      RUNLET_POOL_INSTANCE_TYPES      = local.pool_instance_types_csv
      RUNLET_ALLOWED_INSTANCE_TYPES   = local.allowed_instance_types_csv
      RUNLET_SUBNET_IDS               = local.subnet_ids_csv
      RUNLET_MAX_CONCURRENT_RUNNERS   = tostring(var.max_concurrent_runners)
      RUNLET_RUNNER_TTL_MINUTES       = tostring(var.runner_ttl_minutes)
      RUNLET_JIT_PARAM_PREFIX         = var.jit_param_prefix
      RUNLET_KMS_KEY_ID               = var.kms_key_arn
      RUNLET_QUEUE_URL                = aws_sqs_queue.jobs.url
      RUNLET_CAPACITY_BACKOFF_SECONDS = tostring(var.capacity_backoff_seconds)
      RUNLET_ENABLE_SPOT              = tostring(var.enable_spot)
      RUNLET_T_STANDARD_CREDITS       = tostring(var.t_standard_credits)
    }
  }

  depends_on = [aws_cloudwatch_log_group.provisioner]
  tags       = var.tags
}

resource "aws_lambda_function" "reaper" {
  function_name                  = "${var.name_prefix}-reaper"
  role                           = aws_iam_role.reaper.arn
  handler                        = "bootstrap"
  runtime                        = "provided.al2023"
  architectures                  = ["arm64"]
  memory_size                    = 256
  timeout                        = 30
  reserved_concurrent_executions = var.reaper_reserved_concurrency
  filename                       = var.reaper_zip_path
  source_code_hash               = filebase64sha256(var.reaper_zip_path)

  environment {
    variables = {
      RUNLET_HARD_TTL_MINUTES          = tostring(var.hard_ttl_minutes)
      RUNLET_JIT_PARAM_PREFIX          = var.jit_param_prefix
      RUNLET_JIT_PARAM_MAX_AGE_MINUTES = tostring(var.jit_param_max_age_minutes)
    }
  }

  depends_on = [aws_cloudwatch_log_group.reaper]
  tags       = var.tags
}

resource "aws_lambda_event_source_mapping" "provisioner_sqs" {
  event_source_arn        = aws_sqs_queue.jobs.arn
  function_name           = aws_lambda_function.provisioner.arn
  batch_size              = 1
  function_response_types = ["ReportBatchItemFailures"]

  scaling_config {
    maximum_concurrency = var.provisioner_esm_max_concurrency
  }
}

resource "aws_apigatewayv2_api" "webhook" {
  name          = "${var.name_prefix}-webhook"
  protocol_type = "HTTP"
  tags          = var.tags
}

resource "aws_apigatewayv2_integration" "webhook" {
  api_id                 = aws_apigatewayv2_api.webhook.id
  integration_type       = "AWS_PROXY"
  integration_uri        = aws_lambda_function.webhook.invoke_arn
  payload_format_version = "2.0"
}

resource "aws_apigatewayv2_route" "webhook" {
  api_id    = aws_apigatewayv2_api.webhook.id
  route_key = "POST /webhook"
  target    = "integrations/${aws_apigatewayv2_integration.webhook.id}"
}

resource "aws_apigatewayv2_stage" "default" {
  api_id      = aws_apigatewayv2_api.webhook.id
  name        = "$default"
  auto_deploy = true

  default_route_settings {
    throttling_burst_limit = 20
    throttling_rate_limit  = 10
  }

  access_log_settings {
    destination_arn = aws_cloudwatch_log_group.api_access.arn
    format = jsonencode({
      requestId        = "$context.requestId"
      ip               = "$context.identity.sourceIp"
      requestTime      = "$context.requestTime"
      httpMethod       = "$context.httpMethod"
      routeKey         = "$context.routeKey"
      status           = "$context.status"
      responseLength   = "$context.responseLength"
      integrationError = "$context.integrationErrorMessage"
    })
  }

  tags = var.tags
}

resource "aws_lambda_permission" "apigw_webhook" {
  statement_id  = "AllowExecutionFromAPIGateway"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.webhook.function_name
  principal     = "apigateway.amazonaws.com"
  source_arn    = "${aws_apigatewayv2_api.webhook.execution_arn}/*/*/webhook"
}

resource "aws_scheduler_schedule" "reaper" {
  name                = "${var.name_prefix}-reaper"
  group_name          = "default"
  schedule_expression = "rate(5 minutes)"

  flexible_time_window {
    mode = "OFF"
  }

  target {
    arn      = aws_lambda_function.reaper.arn
    role_arn = aws_iam_role.scheduler.arn
  }
}

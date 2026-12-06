output "webhook_url" {
  value = "${aws_apigatewayv2_api.webhook.api_endpoint}/webhook"
}

output "queue_url" {
  value = aws_sqs_queue.jobs.url
}

output "dlq_arn" {
  value = aws_sqs_queue.dlq.arn
}

output "lambda_function_names" {
  value = {
    webhook     = aws_lambda_function.webhook.function_name
    provisioner = aws_lambda_function.provisioner.function_name
    reaper      = aws_lambda_function.reaper.function_name
  }
}

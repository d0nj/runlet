package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/d0nj/runlet/internal/awsclient"
	"github.com/d0nj/runlet/internal/config"
	"github.com/d0nj/runlet/internal/github"
	"github.com/d0nj/runlet/internal/orchestrator"
	"github.com/d0nj/runlet/internal/webhook"
)

type provisionService interface {
	Provision(ctx context.Context, messageID, receiptHandle string, job *webhook.JobRequest) (orchestrator.ProvisionResult, error)
}

type handler struct {
	service provisionService
	logger  *slog.Logger
}

func newHandler(service provisionService, logger *slog.Logger) *handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &handler{
		service: service,
		logger:  logger,
	}
}

func (h *handler) Handle(ctx context.Context, event events.SQSEvent) (events.SQSEventResponse, error) {
	failures := make([]events.SQSBatchItemFailure, 0)

	for _, record := range event.Records {
		var job webhook.JobRequest
		if err := json.Unmarshal([]byte(record.Body), &job); err != nil {
			h.logger.Error("unmarshal sqs job failed", "message_id", record.MessageId, "error", err)
			failures = append(failures, events.SQSBatchItemFailure{ItemIdentifier: record.MessageId})
			continue
		}

		res, err := h.service.Provision(ctx, record.MessageId, record.ReceiptHandle, &job)
		if err != nil {
			h.logger.Error("provision runner failed", "message_id", record.MessageId, "job_id", job.JobID, "error", err)
			failures = append(failures, events.SQSBatchItemFailure{ItemIdentifier: record.MessageId})
			continue
		}
		if res.Retry {
			h.logger.Info("deferring sqs record for retry", "message_id", record.MessageId, "job_id", job.JobID, "outcome", res.Outcome)
			failures = append(failures, events.SQSBatchItemFailure{ItemIdentifier: record.MessageId})
			continue
		}

		h.logger.Info("processed sqs record", "message_id", record.MessageId, "job_id", job.JobID, "outcome", res.Outcome, "instance_id", res.InstanceID)
	}

	return events.SQSEventResponse{BatchItemFailures: failures}, nil
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := config.LoadProvisioner()
	if err != nil {
		logger.Error("load config failed", "error", err)
		os.Exit(1)
	}

	ctx := context.Background()
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		logger.Error("load aws config failed", "error", err)
		os.Exit(1)
	}

	ssmClient := awsclient.NewSSMClient(ssm.NewFromConfig(awsCfg))
	pemStr, err := ssmClient.GetSecret(ctx, cfg.GitHubPrivateKeyParam)
	if err != nil {
		logger.Error("load github app private key failed", "error", err)
		os.Exit(1)
	}
	privateKey, err := github.ParsePrivateKey([]byte(pemStr))
	if err != nil {
		logger.Error("parse github app private key failed", "error", err)
		os.Exit(1)
	}

	ghClient, err := github.NewClient(cfg.GitHubAPIBaseURL, cfg.GitHubAppID, privateKey, cfg.RunnerScope, nil)
	if err != nil {
		logger.Error("create github client failed", "error", err)
		os.Exit(1)
	}

	ec2Client := awsclient.NewEC2Client(ec2.NewFromConfig(awsCfg))
	sqsClient := awsclient.NewSQSClient(sqs.NewFromConfig(awsCfg))

	prov := orchestrator.NewProvisioner(cfg, ghClient, ec2Client, ssmClient, sqsClient, logger)
	h := newHandler(prov, logger)
	lambda.Start(h.Handle)
}

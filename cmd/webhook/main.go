package main

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"os"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/d0nj/runlet/internal/awsclient"
	"github.com/d0nj/runlet/internal/config"
	"github.com/d0nj/runlet/internal/webhook"
)

type jobEnqueuer interface {
	EnqueueJob(ctx context.Context, queueURL string, job *webhook.JobRequest) error
}

type handler struct {
	cfg     config.WebhookConfig
	secret  []byte
	enqueuer jobEnqueuer
	logger  *slog.Logger
}

func newHandler(cfg config.WebhookConfig, secret []byte, enqueuer jobEnqueuer, logger *slog.Logger) *handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &handler{
		cfg:      cfg,
		secret:   secret,
		enqueuer: enqueuer,
		logger:   logger,
	}
}

func (h *handler) Handle(ctx context.Context, req events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	bodyBytes := []byte(req.Body)
	if req.IsBase64Encoded {
		decoded, err := base64.StdEncoding.DecodeString(req.Body)
		if err != nil {
			return jsonResponse(http.StatusBadRequest, "invalid base64 payload"), nil
		}
		bodyBytes = decoded
	}

	sig := webhook.Header(req.Headers, webhook.SignatureHeader)
	if err := webhook.VerifySignature(bodyBytes, sig, h.secret); err != nil {
		h.logger.Warn("rejected webhook signature", "error", err)
		return jsonResponse(http.StatusUnauthorized, "unauthorized"), nil
	}

	eventType := webhook.Header(req.Headers, webhook.EventHeader)
	deliveryID := webhook.Header(req.Headers, webhook.DeliveryHeader)

	job, skipReason, err := webhook.ParseWorkflowJob(eventType, deliveryID, bodyBytes, h.cfg.PoolLabels)
	if err != nil {
		if errors.Is(err, webhook.ErrAmbiguousPool) || errors.Is(err, webhook.ErrInvalidPayload) {
			h.logger.Warn("invalid webhook payload", "delivery_id", deliveryID, "error", err)
			return jsonResponse(http.StatusBadRequest, err.Error()), nil
		}
		h.logger.Error("failed parsing webhook", "delivery_id", deliveryID, "error", err)
		return jsonResponse(http.StatusInternalServerError, "internal error"), nil
	}

	if job == nil {
		h.logger.Info("ignored webhook event", "delivery_id", deliveryID, "reason", skipReason)
		return jsonResponse(http.StatusOK, skipReason), nil
	}

	if err := h.enqueuer.EnqueueJob(ctx, h.cfg.QueueURL, job); err != nil {
		h.logger.Error("failed enqueuing job", "delivery_id", deliveryID, "job_id", job.JobID, "error", err)
		return jsonResponse(http.StatusInternalServerError, "enqueue failed"), nil
	}

	h.logger.Info("enqueued workflow job", "delivery_id", deliveryID, "job_id", job.JobID, "pool", job.Pool)
	return jsonResponse(http.StatusAccepted, "queued"), nil
}

func jsonResponse(statusCode int, message string) events.APIGatewayV2HTTPResponse {
	return events.APIGatewayV2HTTPResponse{
		StatusCode: statusCode,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       `{"message":` + strconvQuote(message) + `}`,
	}
}

func strconvQuote(s string) string {
	out := make([]byte, 0, len(s)+2)
	out = append(out, '"')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			out = append(out, '\\', '"')
		case '\\':
			out = append(out, '\\', '\\')
		case '\n':
			out = append(out, '\\', 'n')
		case '\r':
			out = append(out, '\\', 'r')
		case '\t':
			out = append(out, '\\', 't')
		default:
			out = append(out, s[i])
		}
	}
	out = append(out, '"')
	return string(out)
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := config.LoadWebhook()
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
	secret, err := ssmClient.GetSecret(ctx, cfg.WebhookSecretParam)
	if err != nil {
		logger.Error("load webhook secret failed", "error", err)
		os.Exit(1)
	}

	sqsClient := awsclient.NewSQSClient(sqs.NewFromConfig(awsCfg))
	h := newHandler(cfg, []byte(secret), sqsClient, logger)
	lambda.Start(h.Handle)
}

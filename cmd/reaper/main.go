package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"

	"github.com/aws/aws-lambda-go/lambda"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/d0nj/runlet/internal/awsclient"
	"github.com/d0nj/runlet/internal/config"
	"github.com/d0nj/runlet/internal/orchestrator"
)

type sweepService interface {
	Sweep(ctx context.Context) (orchestrator.SweepResult, error)
}

type handler struct {
	service sweepService
	logger  *slog.Logger
}

func newHandler(service sweepService, logger *slog.Logger) *handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &handler{
		service: service,
		logger:  logger,
	}
}

func (h *handler) Handle(ctx context.Context, _ json.RawMessage) error {
	res, err := h.service.Sweep(ctx)
	h.logger.Info("reaper sweep complete",
		"terminated_count", len(res.TerminatedInstances),
		"deleted_param_count", len(res.DeletedParameters),
	)
	if err != nil {
		h.logger.Error("reaper sweep failed", "error", err)
		return err
	}
	return nil
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := config.LoadReaper()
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

	ec2Client := awsclient.NewEC2Client(ec2.NewFromConfig(awsCfg))
	ssmClient := awsclient.NewSSMClient(ssm.NewFromConfig(awsCfg))

	reaper := orchestrator.NewReaper(cfg, ec2Client, ssmClient, logger)
	h := newHandler(reaper, logger)
	lambda.Start(h.Handle)
}

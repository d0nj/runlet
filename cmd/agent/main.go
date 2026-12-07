package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/d0nj/runlet/internal/agent"
)

const bootstrapLogPath = "/var/log/runlet-bootstrap.log"

type ssmAdapter struct {
	client *ssm.Client
}

func (s *ssmAdapter) GetParameter(ctx context.Context, name string) (string, error) {
	out, err := s.client.GetParameter(ctx, &ssm.GetParameterInput{
		Name:           aws.String(name),
		WithDecryption: aws.Bool(true),
	})
	if err != nil {
		return "", err
	}
	if out.Parameter == nil || out.Parameter.Value == nil {
		return "", nil
	}
	return aws.ToString(out.Parameter.Value), nil
}

func (s *ssmAdapter) DeleteParameter(ctx context.Context, name string) error {
	_, err := s.client.DeleteParameter(ctx, &ssm.DeleteParameterInput{
		Name: aws.String(name),
	})
	if err == nil {
		return nil
	}
	var notFound *ssmtypes.ParameterNotFound
	if errors.As(err, &notFound) {
		return nil
	}
	return err
}

func run(ctx context.Context) error {
	var out io.Writer = os.Stdout
	logFile, err := os.OpenFile(bootstrapLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stdout, "[runlet-agent] open %s failed: %v\n", bootstrapLogPath, err)
	} else {
		defer logFile.Close()
		out = io.MultiWriter(os.Stdout, logFile)
	}

	ag := &agent.Agent{
		Metadata: agent.NewIMDSClient(),
		Runner:   agent.NewSystemRunner(),
		LogFile:  bootstrapLogPath,
		Output:   out,
		NewSSM: func(ctx context.Context, region string) (agent.SSMClient, error) {
			awsCfg, cfgErr := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
			if cfgErr != nil {
				return nil, cfgErr
			}
			return &ssmAdapter{client: ssm.NewFromConfig(awsCfg)}, nil
		},
	}

	return ag.Run(ctx)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "[runlet-agent] fatal: %v\n", err)
		os.Exit(1)
	}
}

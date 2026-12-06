package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"github.com/aws/aws-lambda-go/events"
	"github.com/d0nj/runlet/internal/orchestrator"
	"github.com/d0nj/runlet/internal/webhook"
)

type fakeProvisioner struct {
	results map[int64]orchestrator.ProvisionResult
	errs    map[int64]error
}

func (f *fakeProvisioner) Provision(ctx context.Context, messageID, receiptHandle string, job *webhook.JobRequest) (orchestrator.ProvisionResult, error) {
	if err := f.errs[job.JobID]; err != nil {
		return orchestrator.ProvisionResult{Retry: true}, err
	}
	return f.results[job.JobID], nil
}

func TestProvisionerHandler(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	encodeJob := func(jobID int64) string {
		raw, err := json.Marshal(webhook.JobRequest{
			InstallationID: 1,
			Owner:          "d0nj",
			Repo:           "runlet",
			JobID:          jobID,
			Pool:           "runlet-arm64",
		})
		if err != nil {
			t.Fatalf("marshal job: %v", err)
		}
		return string(raw)
	}

	svc := &fakeProvisioner{
		results: map[int64]orchestrator.ProvisionResult{
			1: {Outcome: orchestrator.OutcomeLaunched, InstanceID: "i-1", RunnerID: 10},
			2: {Outcome: orchestrator.OutcomeDeferredCapacity, Retry: true},
		},
		errs: map[int64]error{
			3: errors.New("boom"),
		},
	}

	h := newHandler(svc, logger)
	resp, err := h.Handle(context.Background(), events.SQSEvent{
		Records: []events.SQSMessage{
			{MessageId: "msg-ok", ReceiptHandle: "r1", Body: encodeJob(1)},
			{MessageId: "msg-defer", ReceiptHandle: "r2", Body: encodeJob(2)},
			{MessageId: "msg-err", ReceiptHandle: "r3", Body: encodeJob(3)},
			{MessageId: "msg-bad-json", ReceiptHandle: "r4", Body: "{invalid"},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := []events.SQSBatchItemFailure{
		{ItemIdentifier: "msg-defer"},
		{ItemIdentifier: "msg-err"},
		{ItemIdentifier: "msg-bad-json"},
	}
	if !reflect.DeepEqual(resp.BatchItemFailures, want) {
		t.Fatalf("got failures %+v, want %+v", resp.BatchItemFailures, want)
	}
}

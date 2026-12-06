package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/aws/aws-lambda-go/events"
	"github.com/d0nj/runlet/internal/config"
	"github.com/d0nj/runlet/internal/webhook"
)

type fakeEnqueuer struct {
	enqueued []*webhook.JobRequest
	err      error
}

func (f *fakeEnqueuer) EnqueueJob(ctx context.Context, queueURL string, job *webhook.JobRequest) error {
	if f.err != nil {
		return f.err
	}
	f.enqueued = append(f.enqueued, job)
	return nil
}

func signTestBody(body, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func testWebhookConfig() config.WebhookConfig {
	return config.WebhookConfig{
		WebhookSecretParam: "/runlet/webhook-secret",
		QueueURL:           "https://sqs.example/runlet.fifo",
		PoolLabels:         []string{"runlet-arm64", "runlet-x64"},
	}
}

func TestWebhookHandler(t *testing.T) {
	secret := []byte("my-webhook-secret")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	queuedBody := []byte(`{
		"action": "queued",
		"workflow_job": {"id": 42, "run_id": 7, "name": "ci", "labels": ["self-hosted", "runlet-arm64"]},
		"repository": {"name": "runlet", "owner": {"login": "d0nj"}},
		"installation": {"id": 100}
	}`)

	t.Run("401 on invalid signature", func(t *testing.T) {
		h := newHandler(testWebhookConfig(), secret, &fakeEnqueuer{}, logger)
		resp, err := h.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
			Headers: map[string]string{
				"x-hub-signature-256": "sha256=0000000000000000000000000000000000000000000000000000000000000000",
				"x-github-event":      "workflow_job",
			},
			Body: string(queuedBody),
		})
		if err != nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("got status=%d err=%v", resp.StatusCode, err)
		}
	})

	t.Run("200 on ignored event", func(t *testing.T) {
		body := []byte(`{"zen":"keep it simple"}`)
		enq := &fakeEnqueuer{}
		h := newHandler(testWebhookConfig(), secret, enq, logger)
		resp, err := h.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
			Headers: map[string]string{
				"x-hub-signature-256": signTestBody(body, secret),
				"x-github-event":      "ping",
				"x-github-delivery":   "d-ping",
			},
			Body: string(body),
		})
		if err != nil || resp.StatusCode != http.StatusOK || len(enq.enqueued) != 0 {
			t.Fatalf("got status=%d err=%v enqueued=%d", resp.StatusCode, err, len(enq.enqueued))
		}
	})

	t.Run("400 on ambiguous pool", func(t *testing.T) {
		body := []byte(`{
			"action": "queued",
			"workflow_job": {"id": 42, "labels": ["runlet-arm64", "runlet-x64"]},
			"repository": {"name": "runlet", "owner": {"login": "d0nj"}},
			"installation": {"id": 100}
		}`)
		h := newHandler(testWebhookConfig(), secret, &fakeEnqueuer{}, logger)
		resp, err := h.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
			Headers: map[string]string{
				"x-hub-signature-256": signTestBody(body, secret),
				"x-github-event":      "workflow_job",
			},
			Body: string(body),
		})
		if err != nil || resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("got status=%d err=%v", resp.StatusCode, err)
		}
	})

	t.Run("202 queued plain body", func(t *testing.T) {
		enq := &fakeEnqueuer{}
		h := newHandler(testWebhookConfig(), secret, enq, logger)
		resp, err := h.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
			Headers: map[string]string{
				"x-hub-signature-256": signTestBody(queuedBody, secret),
				"x-github-event":      "workflow_job",
				"x-github-delivery":   "d-1",
			},
			Body: string(queuedBody),
		})
		if err != nil || resp.StatusCode != http.StatusAccepted || len(enq.enqueued) != 1 {
			t.Fatalf("got status=%d err=%v enqueued=%d", resp.StatusCode, err, len(enq.enqueued))
		}
		if enq.enqueued[0].JobID != 42 || enq.enqueued[0].Pool != "runlet-arm64" {
			t.Fatalf("unexpected enqueued job: %+v", enq.enqueued[0])
		}
	})

	t.Run("202 queued base64 body", func(t *testing.T) {
		enq := &fakeEnqueuer{}
		h := newHandler(testWebhookConfig(), secret, enq, logger)
		resp, err := h.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
			Headers: map[string]string{
				"x-hub-signature-256": signTestBody(queuedBody, secret),
				"x-github-event":      "workflow_job",
				"x-github-delivery":   "d-b64",
			},
			Body:            base64.StdEncoding.EncodeToString(queuedBody),
			IsBase64Encoded: true,
		})
		if err != nil || resp.StatusCode != http.StatusAccepted || len(enq.enqueued) != 1 {
			t.Fatalf("got status=%d err=%v enqueued=%d", resp.StatusCode, err, len(enq.enqueued))
		}
	})

	t.Run("500 on sqs error", func(t *testing.T) {
		enq := &fakeEnqueuer{err: errors.New("sqs unavailable")}
		h := newHandler(testWebhookConfig(), secret, enq, logger)
		resp, err := h.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
			Headers: map[string]string{
				"x-hub-signature-256": signTestBody(queuedBody, secret),
				"x-github-event":      "workflow_job",
			},
			Body: string(queuedBody),
		})
		if err != nil || resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("got status=%d err=%v", resp.StatusCode, err)
		}
	})
}

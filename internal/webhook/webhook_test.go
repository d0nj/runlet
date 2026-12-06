package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func signPayload(payload, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifySignature(t *testing.T) {
	payload := []byte(`{"action":"queued"}`)
	secret := []byte("top-secret")
	validSig := signPayload(payload, secret)

	cases := []struct {
		name    string
		payload []byte
		sig     string
		secret  []byte
		wantErr error
	}{
		{
			name:    "valid signature",
			payload: payload,
			sig:     validSig,
			secret:  secret,
		},
		{
			name:    "tampered body",
			payload: []byte(`{"action":"completed"}`),
			sig:     validSig,
			secret:  secret,
			wantErr: ErrSignatureMismatch,
		},
		{
			name:    "wrong secret",
			payload: payload,
			sig:     validSig,
			secret:  []byte("wrong-secret"),
			wantErr: ErrSignatureMismatch,
		},
		{
			name:    "empty secret",
			payload: payload,
			sig:     validSig,
			secret:  nil,
			wantErr: ErrEmptySecret,
		},
		{
			name:    "missing signature",
			payload: payload,
			sig:     "   ",
			secret:  secret,
			wantErr: ErrMissingSignature,
		},
		{
			name:    "missing sha256 prefix",
			payload: payload,
			sig:     strings.TrimPrefix(validSig, "sha256="),
			secret:  secret,
			wantErr: ErrInvalidSignatureFormat,
		},
		{
			name:    "uppercase prefix rejected",
			payload: payload,
			sig:     "SHA256=" + strings.TrimPrefix(validSig, "sha256="),
			secret:  secret,
			wantErr: ErrInvalidSignatureFormat,
		},
		{
			name:    "bad hex",
			payload: payload,
			sig:     "sha256=zzzz",
			secret:  secret,
			wantErr: ErrInvalidSignatureFormat,
		},
		{
			name:    "wrong digest length",
			payload: payload,
			sig:     "sha256=deadbeef",
			secret:  secret,
			wantErr: ErrInvalidSignatureFormat,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := VerifySignature(tc.payload, tc.sig, tc.secret)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got err %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestHeader(t *testing.T) {
	headers := map[string]string{
		"X-GitHub-Event":      "workflow_job",
		"x-hub-signature-256": "sha256=abc",
	}

	if got := Header(headers, EventHeader); got != "workflow_job" {
		t.Fatalf("exact header lookup got %q", got)
	}
	if got := Header(headers, SignatureHeader); got != "sha256=abc" {
		t.Fatalf("case-insensitive lookup got %q", got)
	}
	if got := Header(headers, DeliveryHeader); got != "" {
		t.Fatalf("missing header lookup got %q", got)
	}
}

func TestParseWorkflowJob(t *testing.T) {
	pools := []string{"runlet-arm64", "runlet-x64"}

	validBody := []byte(`{
		"action": "queued",
		"workflow_job": {
			"id": 9001,
			"run_id": 42,
			"name": "build-and-test",
			"labels": ["self-hosted", "runlet-arm64"]
		},
		"repository": {
			"name": "runlet",
			"owner": {"login": "d0nj"}
		},
		"installation": {"id": 777}
	}`)

	t.Run("valid queued job", func(t *testing.T) {
		req, reason, err := ParseWorkflowJob(EventWorkflowJob, "deliv-1", validBody, pools)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if reason != "" {
			t.Fatalf("unexpected skip reason: %q", reason)
		}
		if req == nil {
			t.Fatal("expected non-nil JobRequest")
		}
		if req.DeliveryID != "deliv-1" || req.InstallationID != 777 || req.Owner != "d0nj" || req.Repo != "runlet" {
			t.Fatalf("unexpected metadata: %+v", req)
		}
		if req.JobID != 9001 || req.RunID != 42 || req.JobName != "build-and-test" || req.Pool != "runlet-arm64" {
			t.Fatalf("unexpected job fields: %+v", req)
		}
		if !reflect.DeepEqual(req.Labels, []string{"self-hosted", "runlet-arm64"}) {
			t.Fatalf("unexpected labels: %v", req.Labels)
		}
		if req.DeduplicationID() != "job-9001" {
			t.Fatalf("got dedup ID %q", req.DeduplicationID())
		}
		if req.MessageGroupID() != "job-9001" {
			t.Fatalf("got group ID %q", req.MessageGroupID())
		}
	})

	t.Run("case-insensitive and duplicate identical label", func(t *testing.T) {
		body := []byte(`{
			"action": "queued",
			"workflow_job": {
				"id": 100,
				"run_id": 10,
				"name": "ci",
				"labels": ["RUNLET-ARM64", "runlet-arm64"]
			},
			"repository": {"name": "repo", "owner": {"login": "org"}},
			"installation": {"id": 5}
		}`)

		req, reason, err := ParseWorkflowJob(EventWorkflowJob, "d-2", body, pools)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if reason != "" || req == nil || req.Pool != "runlet-arm64" {
			t.Fatalf("got req=%+v reason=%q", req, reason)
		}
	})

	ignoredCases := []struct {
		name       string
		eventType  string
		body       string
		wantReason string
	}{
		{
			name:       "ping event ignored",
			eventType:  "ping",
			body:       `{"zen":"ok"}`,
			wantReason: "ignored event: ping",
		},
		{
			name:       "completed action ignored",
			eventType:  EventWorkflowJob,
			body:       `{"action":"completed","workflow_job":{"id":1,"labels":["runlet-arm64"]}}`,
			wantReason: "ignored action: completed",
		},
		{
			name:       "in_progress action ignored",
			eventType:  EventWorkflowJob,
			body:       `{"action":"in_progress","workflow_job":{"id":1,"labels":["runlet-arm64"]}}`,
			wantReason: "ignored action: in_progress",
		},
		{
			name:       "unmatched label ignored",
			eventType:  EventWorkflowJob,
			body:       `{"action":"queued","workflow_job":{"id":1,"labels":["ubuntu-latest"]},"repository":{"name":"r","owner":{"login":"o"}},"installation":{"id":1}}`,
			wantReason: "no matching pool label",
		},
	}

	for _, tc := range ignoredCases {
		t.Run(tc.name, func(t *testing.T) {
			req, reason, err := ParseWorkflowJob(tc.eventType, "d", []byte(tc.body), pools)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if req != nil {
				t.Fatalf("expected nil request, got %+v", req)
			}
			if reason != tc.wantReason {
				t.Fatalf("got reason %q, want %q", reason, tc.wantReason)
			}
		})
	}

	errorCases := []struct {
		name    string
		body    string
		wantErr error
	}{
		{
			name:    "ambiguous pool labels",
			body:    `{"action":"queued","workflow_job":{"id":1,"labels":["runlet-arm64","runlet-x64"]},"repository":{"name":"r","owner":{"login":"o"}},"installation":{"id":1}}`,
			wantErr: ErrAmbiguousPool,
		},
		{
			name:    "invalid json",
			body:    `{not-json`,
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "missing job id",
			body:    `{"action":"queued","workflow_job":{"id":0,"labels":["runlet-arm64"]},"repository":{"name":"r","owner":{"login":"o"}},"installation":{"id":1}}`,
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "missing installation id",
			body:    `{"action":"queued","workflow_job":{"id":1,"labels":["runlet-arm64"]},"repository":{"name":"r","owner":{"login":"o"}},"installation":{"id":0}}`,
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "missing owner",
			body:    `{"action":"queued","workflow_job":{"id":1,"labels":["runlet-arm64"]},"repository":{"name":"r","owner":{"login":""}},"installation":{"id":1}}`,
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "missing repo",
			body:    `{"action":"queued","workflow_job":{"id":1,"labels":["runlet-arm64"]},"repository":{"name":"","owner":{"login":"o"}},"installation":{"id":1}}`,
			wantErr: ErrInvalidPayload,
		},
	}

	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			req, _, err := ParseWorkflowJob(EventWorkflowJob, "d", []byte(tc.body), pools)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got err %v, want %v", err, tc.wantErr)
			}
			if req != nil {
				t.Fatalf("expected nil request, got %+v", req)
			}
		})
	}
}

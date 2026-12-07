package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
		if req.Action != ActionQueued {
			t.Fatalf("got action %q, want %q", req.Action, ActionQueued)
		}
		if req.DeduplicationID() != "job-9001-queued" {
			t.Fatalf("got dedup ID %q", req.DeduplicationID())
		}
		if req.MessageGroupID() != "job-9001" {
			t.Fatalf("got group ID %q", req.MessageGroupID())
		}
	})

	t.Run("valid completed job shares message group and has distinct dedup id", func(t *testing.T) {
		completedBody := []byte(`{
			"action": "completed",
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

		queuedReq, _, err := ParseWorkflowJob(EventWorkflowJob, "deliv-1", validBody, pools)
		if err != nil {
			t.Fatalf("unexpected queued error: %v", err)
		}
		completedReq, reason, err := ParseWorkflowJob(EventWorkflowJob, "deliv-2", completedBody, pools)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if reason != "" || completedReq == nil {
			t.Fatalf("got req=%+v reason=%q", completedReq, reason)
		}
		if completedReq.Action != ActionCompleted {
			t.Fatalf("got action %q, want %q", completedReq.Action, ActionCompleted)
		}
		if completedReq.DeduplicationID() != "job-9001-completed" {
			t.Fatalf("got dedup ID %q", completedReq.DeduplicationID())
		}
		if completedReq.DeduplicationID() == queuedReq.DeduplicationID() {
			t.Fatalf("expected distinct dedup IDs for queued and completed, both %q", completedReq.DeduplicationID())
		}
		if completedReq.MessageGroupID() != queuedReq.MessageGroupID() || completedReq.MessageGroupID() != "job-9001" {
			t.Fatalf("expected shared group ID job-9001, got queued=%q completed=%q", queuedReq.MessageGroupID(), completedReq.MessageGroupID())
		}

		defaulted := JobRequest{JobID: 9001}
		if defaulted.DeduplicationID() != "job-9001-queued" {
			t.Fatalf("expected empty action to default to queued dedup ID, got %q", defaulted.DeduplicationID())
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

func TestParseWorkflowJobDynamicLabels(t *testing.T) {
	defaultPools := []string{"runlet-ubuntu-24.04", "runlet-ubuntu-24.04-arm64"}

	makeBody := func(labels []string) []byte {
		payload := map[string]any{
			"action": "queued",
			"workflow_job": map[string]any{
				"id":     501,
				"run_id": 88,
				"name":   "dynamic-job",
				"labels": labels,
			},
			"repository": map[string]any{
				"name":  "runlet",
				"owner": map[string]any{"login": "d0nj"},
			},
			"installation": map[string]any{"id": 99},
		}
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal test payload: %v", err)
		}
		return b
	}

	boolPtr := func(v bool) *bool {
		return &v
	}

	successCases := []struct {
		name             string
		pools            []string
		labels           []string
		wantPool         string
		wantInstanceType string
		wantSpot         *bool
	}{
		{
			name:     "standalone runlet defaults to first non-arm64 pool",
			pools:    defaultPools,
			labels:   []string{"runlet"},
			wantPool: "runlet-ubuntu-24.04",
		},
		{
			name:     "standalone runlet case-insensitive",
			pools:    defaultPools,
			labels:   []string{"RUNLET"},
			wantPool: "runlet-ubuntu-24.04",
		},
		{
			name:     "runlet with arch=x64",
			pools:    defaultPools,
			labels:   []string{"runlet", "arch=x64"},
			wantPool: "runlet-ubuntu-24.04",
		},
		{
			name:     "runlet with arch=amd64",
			pools:    defaultPools,
			labels:   []string{"runlet", "ARCH=AMD64"},
			wantPool: "runlet-ubuntu-24.04",
		},
		{
			name:     "runlet with arch=x86_64",
			pools:    defaultPools,
			labels:   []string{"runlet", "arch=x86_64"},
			wantPool: "runlet-ubuntu-24.04",
		},
		{
			name:     "runlet with arch=arm64",
			pools:    defaultPools,
			labels:   []string{"runlet", "arch=arm64"},
			wantPool: "runlet-ubuntu-24.04-arm64",
		},
		{
			name:     "runlet with arch=aarch64",
			pools:    defaultPools,
			labels:   []string{"runlet", "Arch=AARCH64"},
			wantPool: "runlet-ubuntu-24.04-arm64",
		},
		{
			name:     "explicit x64 pool with compatible arch=amd64",
			pools:    defaultPools,
			labels:   []string{"runlet-ubuntu-24.04", "arch=amd64"},
			wantPool: "runlet-ubuntu-24.04",
		},
		{
			name:     "explicit arm64 pool with compatible arch=aarch64",
			pools:    defaultPools,
			labels:   []string{"runlet-ubuntu-24.04-ARM64", "arch=aarch64"},
			wantPool: "runlet-ubuntu-24.04-arm64",
		},
		{
			name:             "instance and spot=true parsed and lowercased",
			pools:            defaultPools,
			labels:           []string{"runlet", "arch=arm64", "INSTANCE=C7G.XLARGE", "SPOT=TRUE"},
			wantPool:         "runlet-ubuntu-24.04-arm64",
			wantInstanceType: "c7g.xlarge",
			wantSpot:         boolPtr(true),
		},
		{
			name:             "spot=false parsed",
			pools:            defaultPools,
			labels:           []string{"runlet-ubuntu-24.04", "instance=m6i.large", "spot=false"},
			wantPool:         "runlet-ubuntu-24.04",
			wantInstanceType: "m6i.large",
			wantSpot:         boolPtr(false),
		},
		{
			name:             "identical repeated arch, instance, and spot are idempotent",
			pools:            defaultPools,
			labels:           []string{"runlet", "arch=amd64", "arch=x64", "instance=t3.medium", "INSTANCE=T3.MEDIUM", "spot=true", "spot=1"},
			wantPool:         "runlet-ubuntu-24.04",
			wantInstanceType: "t3.medium",
			wantSpot:         boolPtr(true),
		},
		{
			name:             "explicit pool takes precedence over standalone runlet",
			pools:            defaultPools,
			labels:           []string{"runlet", "runlet-ubuntu-24.04-arm64"},
			wantPool:         "runlet-ubuntu-24.04-arm64",
		},
	}

	for _, tc := range successCases {
		t.Run(tc.name, func(t *testing.T) {
			req, reason, err := ParseWorkflowJob(EventWorkflowJob, "deliv-dyn", makeBody(tc.labels), tc.pools)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if reason != "" || req == nil {
				t.Fatalf("expected matched request, got req=%+v reason=%q", req, reason)
			}
			if req.Pool != tc.wantPool {
				t.Fatalf("got pool %q, want %q", req.Pool, tc.wantPool)
			}
			if req.InstanceType != tc.wantInstanceType {
				t.Fatalf("got instance type %q, want %q", req.InstanceType, tc.wantInstanceType)
			}
			if (req.Spot == nil) != (tc.wantSpot == nil) || (req.Spot != nil && *req.Spot != *tc.wantSpot) {
				t.Fatalf("got spot %v, want %v", req.Spot, tc.wantSpot)
			}
		})
	}

	skipCases := []struct {
		name       string
		pools      []string
		labels     []string
		wantReason string
	}{
		{
			name:       "runlet without arch when only arm64 pool configured",
			pools:      []string{"runlet-ubuntu-24.04-arm64"},
			labels:     []string{"runlet"},
			wantReason: "no matching pool label",
		},
		{
			name:       "runlet arch=arm64 when only x64 pool configured",
			pools:      []string{"runlet-ubuntu-24.04"},
			labels:     []string{"runlet", "arch=arm64"},
			wantReason: "no matching pool label",
		},
		{
			name:       "unrelated job with modifier-like labels still ignored",
			pools:      defaultPools,
			labels:     []string{"ubuntu-latest", "arch=mips"},
			wantReason: "no matching pool label",
		},
	}

	for _, tc := range skipCases {
		t.Run(tc.name, func(t *testing.T) {
			req, reason, err := ParseWorkflowJob(EventWorkflowJob, "deliv-skip", makeBody(tc.labels), tc.pools)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if req != nil || reason != tc.wantReason {
				t.Fatalf("got req=%+v reason=%q, want nil and %q", req, reason, tc.wantReason)
			}
		})
	}

	errorCases := []struct {
		name    string
		labels  []string
		wantErr error
	}{
		{
			name:    "explicit x64 pool mismatched with arch=arm64",
			labels:  []string{"runlet-ubuntu-24.04", "arch=arm64"},
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "explicit arm64 pool mismatched with arch=x64",
			labels:  []string{"runlet-ubuntu-24.04-arm64", "arch=x64"},
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "unknown arch value",
			labels:  []string{"runlet", "arch=ppc64le"},
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "empty arch value",
			labels:  []string{"runlet", "arch="},
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "conflicting arch values",
			labels:  []string{"runlet", "arch=x64", "arch=arm64"},
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "malformed instance missing dot",
			labels:  []string{"runlet", "instance=t4g"},
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "malformed instance starts with digit",
			labels:  []string{"runlet", "instance=1t4g.medium"},
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "malformed instance hyphen after dot",
			labels:  []string{"runlet", "instance=c7g.x-large"},
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "conflicting instance values",
			labels:  []string{"runlet", "instance=t3.small", "instance=t3.medium"},
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "malformed spot value",
			labels:  []string{"runlet", "spot=maybe"},
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "conflicting spot values",
			labels:  []string{"runlet", "spot=true", "spot=false"},
			wantErr: ErrInvalidPayload,
		},
		{
			name:    "multiple distinct explicit pools",
			labels:  []string{"runlet-ubuntu-24.04", "runlet-ubuntu-24.04-arm64"},
			wantErr: ErrAmbiguousPool,
		},
	}

	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			req, _, err := ParseWorkflowJob(EventWorkflowJob, "deliv-err", makeBody(tc.labels), defaultPools)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got err %v, want %v", err, tc.wantErr)
			}
			if req != nil {
				t.Fatalf("expected nil request, got %+v", req)
			}
		})
	}
}

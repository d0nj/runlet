package orchestrator

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/d0nj/runlet/internal/awsclient"
	"github.com/d0nj/runlet/internal/config"
	"github.com/d0nj/runlet/internal/github"
	"github.com/d0nj/runlet/internal/webhook"
	"github.com/aws/smithy-go"
)

type fakeGitHub struct {
	token      string
	tokenErr   error
	jobStatus  github.JobStatus
	jobErr     error
	jitConfig  github.JITConfig
	jitErr     error
	deleteErr  error
	lastJITReq github.JITConfigRequest
	deletedIDs []int64
}

func (f *fakeGitHub) CreateInstallationToken(ctx context.Context, installationID int64, repo string) (string, error) {
	if f.tokenErr != nil {
		return "", f.tokenErr
	}
	return f.token, nil
}

func (f *fakeGitHub) GetWorkflowJob(ctx context.Context, token, owner, repo string, jobID int64) (github.JobStatus, error) {
	if f.jobErr != nil {
		return github.JobStatus{}, f.jobErr
	}
	return f.jobStatus, nil
}

func (f *fakeGitHub) GenerateJITConfig(ctx context.Context, token string, req github.JITConfigRequest) (github.JITConfig, error) {
	f.lastJITReq = req
	if f.jitErr != nil {
		return github.JITConfig{}, f.jitErr
	}
	return f.jitConfig, nil
}

func (f *fakeGitHub) DeleteRunner(ctx context.Context, token, owner, repo string, runnerID int64) error {
	f.deletedIDs = append(f.deletedIDs, runnerID)
	return f.deleteErr
}

type fakeEC2 struct {
	instances      []awsclient.ManagedInstance
	listErr        error
	launchFn       func(params awsclient.LaunchParams) (string, error)
	launchCalls    []awsclient.LaunchParams
	terminatedIDs  []string
	terminateErr   error
}

func (f *fakeEC2) ListManagedInstances(ctx context.Context) ([]awsclient.ManagedInstance, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.instances, nil
}

func (f *fakeEC2) LaunchInstance(ctx context.Context, params awsclient.LaunchParams) (string, error) {
	f.launchCalls = append(f.launchCalls, params)
	if f.launchFn != nil {
		return f.launchFn(params)
	}
	return "i-0123456789abcdef0", nil
}

func (f *fakeEC2) TerminateInstances(ctx context.Context, instanceIDs []string) error {
	f.terminatedIDs = append(f.terminatedIDs, instanceIDs...)
	return f.terminateErr
}

type fakeSSM struct {
	putCalls    []ssmPutCall
	putErr      error
	params      []awsclient.SSMParameter
	listErr     error
	deleted     []string
	deleteErrFn func(name string) error
}

type ssmPutCall struct {
	name        string
	value       string
	kmsKeyID    string
	ownerUserID string
	expiresAt   time.Time
}

func (f *fakeSSM) PutJITConfig(ctx context.Context, name, value, kmsKeyID, ownerUserID string, expiresAt time.Time) error {
	f.putCalls = append(f.putCalls, ssmPutCall{
		name:        name,
		value:       value,
		kmsKeyID:    kmsKeyID,
		ownerUserID: ownerUserID,
		expiresAt:   expiresAt,
	})
	return f.putErr
}

func (f *fakeSSM) ListJITParameters(ctx context.Context, prefix string) ([]awsclient.SSMParameter, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.params, nil
}

func (f *fakeSSM) DeleteParameter(ctx context.Context, name string) error {
	if f.deleteErrFn != nil {
		if err := f.deleteErrFn(name); err != nil {
			return err
		}
	}
	f.deleted = append(f.deleted, name)
	return nil
}

type fakeSQS struct {
	visibilityCalls []time.Duration
	err             error
}

func (f *fakeSQS) ChangeVisibility(ctx context.Context, queueURL, receiptHandle string, timeout time.Duration) error {
	f.visibilityCalls = append(f.visibilityCalls, timeout)
	return f.err
}

func testProvisionerConfig() config.ProvisionerConfig {
	return config.ProvisionerConfig{
		GitHubAppID:          42,
		GitHubPrivateKeyParam: "/runlet/key",
		GitHubAPIBaseURL:     "https://api.github.com",
		RunnerScope:          "repo",
		RunnerGroupID:        1,
		RunnerRoleUniqueID:   "AROARUNNER123",
		PoolTemplates:        map[string]string{"runlet-arm64": "lt-arm64"},
		SubnetIDs:            []string{"subnet-a", "subnet-b"},
		MaxConcurrentRunners: 3,
		RunnerTTL:            60 * time.Minute,
		JITParamPrefix:       "/runlet/jit",
		QueueURL:             "https://sqs.example/runlet.fifo",
		CapacityBackoff:      30 * time.Second,
	}
}

func testJobRequest() *webhook.JobRequest {
	return &webhook.JobRequest{
		DeliveryID:     "deliv-1",
		InstallationID: 99,
		Owner:          "d0nj",
		Repo:           "runlet",
		JobID:          5001,
		RunID:          101,
		JobName:        "test",
		Pool:           "runlet-arm64",
		Labels:         []string{"self-hosted", "runlet-arm64"},
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestProvisionerHappyPath(t *testing.T) {
	fixedNow := time.Unix(1700000000, 0).UTC()
	gh := &fakeGitHub{
		token:     "ghs_tok",
		jobStatus: github.JobStatus{ID: 5001, Status: "queued"},
		jitConfig: github.JITConfig{RunnerID: 88, RunnerName: "runlet-i-0123456789abcdef0", EncodedConfig: "jit-blob"},
	}
	ec2 := &fakeEC2{}
	ssm := &fakeSSM{}
	sqs := &fakeSQS{}

	p := NewProvisioner(testProvisionerConfig(), gh, ec2, ssm, sqs, discardLogger())
	p.now = func() time.Time { return fixedNow }

	res, err := p.Provision(context.Background(), "msg-1", "rcpt-1", testJobRequest())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Outcome != OutcomeLaunched || res.InstanceID != "i-0123456789abcdef0" || res.RunnerID != 88 || res.Retry {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(ec2.launchCalls) != 1 || ec2.launchCalls[0].LaunchTemplateID != "lt-arm64" || ec2.launchCalls[0].SubnetID != "subnet-a" {
		t.Fatalf("unexpected launch calls: %+v", ec2.launchCalls)
	}
	if len(ssm.putCalls) != 1 {
		t.Fatalf("expected 1 ssm put, got %d", len(ssm.putCalls))
	}
	put := ssm.putCalls[0]
	if put.name != "/runlet/jit/i-0123456789abcdef0" || put.value != "jit-blob" {
		t.Fatalf("unexpected ssm put: %+v", put)
	}
	if put.ownerUserID != "AROARUNNER123:i-0123456789abcdef0" {
		t.Fatalf("got ownerUserID %q", put.ownerUserID)
	}
	if !put.expiresAt.Equal(fixedNow.Add(60 * time.Minute)) {
		t.Fatalf("unexpected expiresAt: %v", put.expiresAt)
	}
}

func TestProvisionerSkipsAndDeferrals(t *testing.T) {
	t.Run("unknown pool", func(t *testing.T) {
		job := testJobRequest()
		job.Pool = "unknown-pool"
		p := NewProvisioner(testProvisionerConfig(), &fakeGitHub{}, &fakeEC2{}, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", job)
		if err != nil || res.Outcome != OutcomeSkippedUnknownPool || res.Retry {
			t.Fatalf("got res=%+v err=%v", res, err)
		}
	})

	t.Run("duplicate job already active", func(t *testing.T) {
		ec2 := &fakeEC2{instances: []awsclient.ManagedInstance{{ID: "i-existing", JobID: "5001"}}}
		p := NewProvisioner(testProvisionerConfig(), &fakeGitHub{}, ec2, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", testJobRequest())
		if err != nil || res.Outcome != OutcomeSkippedDuplicate || res.InstanceID != "i-existing" || res.Retry {
			t.Fatalf("got res=%+v err=%v", res, err)
		}
	})

	t.Run("max concurrent runners defers with visibility backoff", func(t *testing.T) {
		ec2 := &fakeEC2{instances: []awsclient.ManagedInstance{
			{ID: "i-1", JobID: "1"},
			{ID: "i-2", JobID: "2"},
			{ID: "i-3", JobID: "3"},
		}}
		sqs := &fakeSQS{}
		p := NewProvisioner(testProvisionerConfig(), &fakeGitHub{}, ec2, &fakeSSM{}, sqs, discardLogger())
		res, err := p.Provision(context.Background(), "m", "rcpt-1", testJobRequest())
		if err != nil || res.Outcome != OutcomeDeferredCapacity || !res.Retry {
			t.Fatalf("got res=%+v err=%v", res, err)
		}
		if len(sqs.visibilityCalls) != 1 || sqs.visibilityCalls[0] != 30*time.Second {
			t.Fatalf("unexpected visibility calls: %v", sqs.visibilityCalls)
		}
	})

	t.Run("job no longer queued", func(t *testing.T) {
		gh := &fakeGitHub{
			token:     "tok",
			jobStatus: github.JobStatus{ID: 5001, Status: "completed"},
		}
		ec2 := &fakeEC2{}
		p := NewProvisioner(testProvisionerConfig(), gh, ec2, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", testJobRequest())
		if err != nil || res.Outcome != OutcomeSkippedNotQueued || res.Retry || len(ec2.launchCalls) != 0 {
			t.Fatalf("got res=%+v err=%v launches=%d", res, err, len(ec2.launchCalls))
		}
	})

	t.Run("job 404 skipped", func(t *testing.T) {
		gh := &fakeGitHub{
			token:  "tok",
			jobErr: &github.APIError{StatusCode: 404, Method: "GET", Path: "/job", Message: "Not Found"},
		}
		p := NewProvisioner(testProvisionerConfig(), gh, &fakeEC2{}, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", testJobRequest())
		if err != nil || res.Outcome != OutcomeSkippedNotQueued || res.Retry {
			t.Fatalf("got res=%+v err=%v", res, err)
		}
	})
}

func TestProvisionerSpotFallbackAndClientToken(t *testing.T) {
	cfg := testProvisionerConfig()
	cfg.EnableSpot = true

	gh := &fakeGitHub{
		token:     "tok",
		jobStatus: github.JobStatus{ID: 5001, Status: "queued"},
		jitConfig: github.JITConfig{RunnerID: 7, RunnerName: "runlet-i-od", EncodedConfig: "blob"},
	}
	ec2 := &fakeEC2{
		launchFn: func(params awsclient.LaunchParams) (string, error) {
			if params.Spot || params.SubnetID == "subnet-a" {
				return "", &smithy.GenericAPIError{Code: "InsufficientInstanceCapacity", Message: "no capacity"}
			}
			return "i-od", nil
		},
	}
	ssm := &fakeSSM{}

	longMsgID := strings.Repeat("a", 80)
	p := NewProvisioner(cfg, gh, ec2, ssm, &fakeSQS{}, discardLogger())
	res, err := p.Provision(context.Background(), longMsgID, "rcpt", testJobRequest())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Outcome != OutcomeLaunched || res.InstanceID != "i-od" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(ec2.launchCalls) != 4 {
		t.Fatalf("expected 4 launch attempts (2 spot + 2 on-demand), got %d", len(ec2.launchCalls))
	}
	seenTokens := make(map[string]struct{}, 4)
	for _, call := range ec2.launchCalls {
		if len(call.ClientToken) == 0 || len(call.ClientToken) > 64 {
			t.Fatalf("invalid client token length %d: %q", len(call.ClientToken), call.ClientToken)
		}
		if _, dup := seenTokens[call.ClientToken]; dup {
			t.Fatalf("duplicate client token across fallback attempts: %q", call.ClientToken)
		}
		seenTokens[call.ClientToken] = struct{}{}
	}
}

func TestProvisionerRollbacks(t *testing.T) {
	t.Run("jit failure terminates ec2", func(t *testing.T) {
		gh := &fakeGitHub{
			token:     "tok",
			jobStatus: github.JobStatus{ID: 5001, Status: "queued"},
			jitErr:    errors.New("github 500"),
		}
		ec2 := &fakeEC2{}
		p := NewProvisioner(testProvisionerConfig(), gh, ec2, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", testJobRequest())
		if err == nil || !res.Retry {
			t.Fatalf("expected retryable error, got res=%+v err=%v", res, err)
		}
		if !reflect.DeepEqual(ec2.terminatedIDs, []string{"i-0123456789abcdef0"}) {
			t.Fatalf("expected rollback terminate, got %v", ec2.terminatedIDs)
		}
		if len(gh.deletedIDs) != 0 {
			t.Fatalf("did not expect runner delete, got %v", gh.deletedIDs)
		}
	})

	t.Run("ssm failure deletes runner and terminates ec2", func(t *testing.T) {
		gh := &fakeGitHub{
			token:     "tok",
			jobStatus: github.JobStatus{ID: 5001, Status: "queued"},
			jitConfig: github.JITConfig{RunnerID: 91, RunnerName: "r", EncodedConfig: "blob"},
		}
		ec2 := &fakeEC2{}
		ssm := &fakeSSM{putErr: errors.New("ssm unavailable")}
		p := NewProvisioner(testProvisionerConfig(), gh, ec2, ssm, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", testJobRequest())
		if err == nil || !res.Retry {
			t.Fatalf("expected retryable error, got res=%+v err=%v", res, err)
		}
		if !reflect.DeepEqual(gh.deletedIDs, []int64{91}) {
			t.Fatalf("expected runner 91 deleted, got %v", gh.deletedIDs)
		}
		if !reflect.DeepEqual(ec2.terminatedIDs, []string{"i-0123456789abcdef0"}) {
			t.Fatalf("expected instance terminated, got %v", ec2.terminatedIDs)
		}
	})
}

func TestReaperSweep(t *testing.T) {
	now := time.Unix(1700005000, 0).UTC()
	cfg := config.ReaperConfig{
		HardTTL:        75 * time.Minute,
		JITParamPrefix: "/runlet/jit",
		JITParamMaxAge: 10 * time.Minute,
	}

	ec2 := &fakeEC2{
		instances: []awsclient.ManagedInstance{
			{ID: "i-healthy", LaunchTime: now.Add(-15 * time.Minute), ExpiresAt: now.Add(45 * time.Minute), HasExpiresAt: true},
			{ID: "i-tag-expired", LaunchTime: now.Add(-60 * time.Minute), ExpiresAt: now.Add(-1 * time.Second), HasExpiresAt: true},
			{ID: "i-hard-ttl", LaunchTime: now.Add(-80 * time.Minute), HasExpiresAt: false},
		},
	}
	ssm := &fakeSSM{
		params: []awsclient.SSMParameter{
			{Name: "/runlet/jit/i-fresh", LastModified: now.Add(-2 * time.Minute)},
			{Name: "/runlet/jit/i-stale", LastModified: now.Add(-15 * time.Minute)},
		},
	}

	reaper := NewReaper(cfg, ec2, ssm, discardLogger())
	reaper.now = func() time.Time { return now }

	res, err := reaper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantInst := []string{"i-tag-expired", "i-hard-ttl"}
	if !reflect.DeepEqual(res.TerminatedInstances, wantInst) || !reflect.DeepEqual(ec2.terminatedIDs, wantInst) {
		t.Fatalf("got terminated %v, want %v", res.TerminatedInstances, wantInst)
	}
	wantParams := []string{"/runlet/jit/i-stale"}
	if !reflect.DeepEqual(res.DeletedParameters, wantParams) || !reflect.DeepEqual(ssm.deleted, wantParams) {
		t.Fatalf("got deleted %v, want %v", res.DeletedParameters, wantParams)
	}

	t.Run("ec2 failure does not skip ssm sweep", func(t *testing.T) {
		ec2Err := &fakeEC2{listErr: errors.New("ec2 error")}
		ssmOk := &fakeSSM{
			params: []awsclient.SSMParameter{{Name: "/runlet/jit/i-old", LastModified: now.Add(-20 * time.Minute)}},
		}
		r := NewReaper(cfg, ec2Err, ssmOk, discardLogger())
		r.now = func() time.Time { return now }

		out, err := r.Sweep(context.Background())
		if err == nil {
			t.Fatal("expected error from ec2 sweep")
		}
		if !reflect.DeepEqual(out.DeletedParameters, []string{"/runlet/jit/i-old"}) {
			t.Fatalf("expected ssm sweep to succeed despite ec2 error, got %v", out.DeletedParameters)
		}
	})
}

func TestProvisionerInstanceGuardrailsAndOverrides(t *testing.T) {
	newHappyGitHub := func() *fakeGitHub {
		return &fakeGitHub{
			token:     "ghs_tok",
			jobStatus: github.JobStatus{ID: 5001, Status: "queued"},
			jitConfig: github.JITConfig{RunnerID: 88, RunnerName: "runlet-i-0123456789abcdef0", EncodedConfig: "jit-blob"},
		}
	}
	boolPtr := func(v bool) *bool {
		return &v
	}

	t.Run("empty allowlist denies dynamic instance override by default", func(t *testing.T) {
		cfg := testProvisionerConfig()
		job := testJobRequest()
		job.InstanceType = "t4g.medium"

		ec2 := &fakeEC2{}
		p := NewProvisioner(cfg, &fakeGitHub{}, ec2, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", job)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Outcome != OutcomeSkippedDisallowedInstance || res.Retry || len(ec2.launchCalls) != 0 {
			t.Fatalf("got res=%+v launches=%d", res, len(ec2.launchCalls))
		}
	})

	t.Run("disallowed instance type skipped without retry", func(t *testing.T) {
		cfg := testProvisionerConfig()
		cfg.AllowedInstanceTypes = []string{"t4g.medium", "c7g.large"}
		job := testJobRequest()
		job.InstanceType = "c7g.8xlarge"

		ec2 := &fakeEC2{}
		p := NewProvisioner(cfg, &fakeGitHub{}, ec2, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", job)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Outcome != OutcomeSkippedDisallowedInstance || res.Retry || len(ec2.launchCalls) != 0 {
			t.Fatalf("got res=%+v launches=%d", res, len(ec2.launchCalls))
		}
	})

	t.Run("arch mismatch on arm64 pool with x64 instance", func(t *testing.T) {
		cfg := testProvisionerConfig()
		cfg.AllowedInstanceTypes = []string{"t3.medium", "c6i.large"}
		job := testJobRequest()
		job.Pool = "runlet-arm64"
		job.InstanceType = "c6i.large"

		ec2 := &fakeEC2{}
		p := NewProvisioner(cfg, &fakeGitHub{}, ec2, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", job)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Outcome != OutcomeSkippedArchMismatch || res.Retry || len(ec2.launchCalls) != 0 {
			t.Fatalf("got res=%+v launches=%d", res, len(ec2.launchCalls))
		}
	})

	t.Run("arch mismatch on x64 pool with arm64 instance", func(t *testing.T) {
		cfg := testProvisionerConfig()
		cfg.PoolTemplates = map[string]string{"runlet-ubuntu-24.04": "lt-x64"}
		cfg.AllowedInstanceTypes = []string{"c7g.large"}
		job := testJobRequest()
		job.Pool = "runlet-ubuntu-24.04"
		job.InstanceType = "c7g.large"

		ec2 := &fakeEC2{}
		p := NewProvisioner(cfg, &fakeGitHub{}, ec2, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", job)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Outcome != OutcomeSkippedArchMismatch || res.Retry || len(ec2.launchCalls) != 0 {
			t.Fatalf("got res=%+v launches=%d", res, len(ec2.launchCalls))
		}
	})

	t.Run("pool instance types determines custom pool architecture", func(t *testing.T) {
		cfg := testProvisionerConfig()
		cfg.PoolTemplates = map[string]string{"runlet-graviton": "lt-grav"}
		cfg.PoolInstanceTypes = map[string]string{"runlet-graviton": "c7g.large"}
		cfg.AllowedInstanceTypes = []string{"c6i.large", "m7g.xlarge"}

		jobBad := testJobRequest()
		jobBad.Pool = "runlet-graviton"
		jobBad.InstanceType = "c6i.large"

		p := NewProvisioner(cfg, newHappyGitHub(), &fakeEC2{}, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", jobBad)
		if err != nil || res.Outcome != OutcomeSkippedArchMismatch {
			t.Fatalf("expected arch mismatch, got res=%+v err=%v", res, err)
		}

		jobGood := testJobRequest()
		jobGood.Pool = "runlet-graviton"
		jobGood.InstanceType = "m7g.xlarge"

		ec2 := &fakeEC2{}
		p2 := NewProvisioner(cfg, newHappyGitHub(), ec2, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err = p2.Provision(context.Background(), "m", "r", jobGood)
		if err != nil || res.Outcome != OutcomeLaunched {
			t.Fatalf("expected launched, got res=%+v err=%v", res, err)
		}
		if len(ec2.launchCalls) != 1 || ec2.launchCalls[0].InstanceType != "m7g.xlarge" || ec2.launchCalls[0].StandardCPUCredits {
			t.Fatalf("unexpected launch call: %+v", ec2.launchCalls)
		}
	})

	t.Run("standard cpu credits respects RUNLET_T_STANDARD_CREDITS for t-family vs c-family", func(t *testing.T) {
		cases := []struct {
			name            string
			standardCredits bool
			pool            string
			poolTypes       map[string]string
			jobInstance     string
			wantInstance    string
			wantCredits     bool
		}{
			{
				name:            "default false leaves t4g override unlimited",
				standardCredits: false,
				pool:            "runlet-arm64",
				jobInstance:     "t4g.medium",
				wantInstance:    "t4g.medium",
				wantCredits:     false,
			},
			{
				name:            "default false leaves pool default t-family unlimited",
				standardCredits: false,
				pool:            "runlet-arm64",
				poolTypes:       map[string]string{"RUNLET-ARM64": "t4g.small"},
				jobInstance:     "",
				wantInstance:    "",
				wantCredits:     false,
			},
			{
				name:            "true enables standard cpu credits for t4g override",
				standardCredits: true,
				pool:            "runlet-arm64",
				jobInstance:     "t4g.medium",
				wantInstance:    "t4g.medium",
				wantCredits:     true,
			},
			{
				name:            "true disables standard cpu credits for c7g override",
				standardCredits: true,
				pool:            "runlet-arm64",
				poolTypes:       map[string]string{"runlet-arm64": "t4g.small"},
				jobInstance:     "c7g.large",
				wantInstance:    "c7g.large",
				wantCredits:     false,
			},
			{
				name:            "true enables standard cpu credits for pool default t-family",
				standardCredits: true,
				pool:            "runlet-arm64",
				poolTypes:       map[string]string{"RUNLET-ARM64": "t4g.small"},
				jobInstance:     "",
				wantInstance:    "",
				wantCredits:     true,
			},
			{
				name:            "true disables standard cpu credits for pool default c-family",
				standardCredits: true,
				pool:            "runlet-arm64",
				poolTypes:       map[string]string{"runlet-arm64": "c7g.large"},
				jobInstance:     "",
				wantInstance:    "",
				wantCredits:     false,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cfg := testProvisionerConfig()
				cfg.StandardCPUCredits = tc.standardCredits
				cfg.PoolInstanceTypes = tc.poolTypes
				cfg.AllowedInstanceTypes = []string{"T4G.MEDIUM", "c7g.large"}

				job := testJobRequest()
				job.Pool = tc.pool
				job.InstanceType = tc.jobInstance

				ec2 := &fakeEC2{}
				p := NewProvisioner(cfg, newHappyGitHub(), ec2, &fakeSSM{}, &fakeSQS{}, discardLogger())
				res, err := p.Provision(context.Background(), "m", "r", job)
				if err != nil || res.Outcome != OutcomeLaunched {
					t.Fatalf("got res=%+v err=%v", res, err)
				}
				if len(ec2.launchCalls) != 1 {
					t.Fatalf("expected 1 launch call, got %d", len(ec2.launchCalls))
				}
				call := ec2.launchCalls[0]
				if call.InstanceType != tc.wantInstance || call.StandardCPUCredits != tc.wantCredits {
					t.Fatalf("got instance=%q credits=%v, want instance=%q credits=%v",
						call.InstanceType, call.StandardCPUCredits, tc.wantInstance, tc.wantCredits)
				}
			})
		}
	})

	t.Run("spot=true overrides EnableSpot=false", func(t *testing.T) {
		cfg := testProvisionerConfig()
		cfg.EnableSpot = false
		job := testJobRequest()
		job.Spot = boolPtr(true)

		ec2 := &fakeEC2{}
		p := NewProvisioner(cfg, newHappyGitHub(), ec2, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", job)
		if err != nil || res.Outcome != OutcomeLaunched {
			t.Fatalf("got res=%+v err=%v", res, err)
		}
		if len(ec2.launchCalls) != 1 || !ec2.launchCalls[0].Spot {
			t.Fatalf("expected Spot=true launch call, got %+v", ec2.launchCalls)
		}
	})

	t.Run("spot=false overrides EnableSpot=true", func(t *testing.T) {
		cfg := testProvisionerConfig()
		cfg.EnableSpot = true
		job := testJobRequest()
		job.Spot = boolPtr(false)

		ec2 := &fakeEC2{}
		p := NewProvisioner(cfg, newHappyGitHub(), ec2, &fakeSSM{}, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", job)
		if err != nil || res.Outcome != OutcomeLaunched {
			t.Fatalf("got res=%+v err=%v", res, err)
		}
		if len(ec2.launchCalls) != 1 || ec2.launchCalls[0].Spot {
			t.Fatalf("expected Spot=false launch call, got %+v", ec2.launchCalls)
		}
	})
}

func TestProvisionerCompletedCleanup(t *testing.T) {
	t.Run("terminates matching active instance and deletes jit param even at max capacity", func(t *testing.T) {
		cfg := testProvisionerConfig()
		cfg.MaxConcurrentRunners = 1

		gh := &fakeGitHub{
			tokenErr: errors.New("github should not be called"),
		}
		ec2 := &fakeEC2{
			instances: []awsclient.ManagedInstance{
				{ID: "i-other", JobID: "9999"},
				{ID: "i-match", JobID: "5001"},
			},
		}
		ssm := &fakeSSM{}
		sqs := &fakeSQS{}

		job := testJobRequest()
		job.Action = webhook.ActionCompleted

		p := NewProvisioner(cfg, gh, ec2, ssm, sqs, discardLogger())
		res, err := p.Provision(context.Background(), "m", "rcpt-1", job)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Outcome != OutcomeTerminatedCompleted || res.Retry {
			t.Fatalf("got res=%+v, want terminated_completed without retry", res)
		}
		if !reflect.DeepEqual(ec2.terminatedIDs, []string{"i-match"}) {
			t.Fatalf("got terminated %v, want [i-match]", ec2.terminatedIDs)
		}
		if !reflect.DeepEqual(ssm.deleted, []string{"/runlet/jit/i-match"}) {
			t.Fatalf("got deleted params %v, want [/runlet/jit/i-match]", ssm.deleted)
		}
		if len(ec2.launchCalls) != 0 || len(sqs.visibilityCalls) != 0 {
			t.Fatalf("unexpected launch=%d or visibility=%d calls", len(ec2.launchCalls), len(sqs.visibilityCalls))
		}
	})

	t.Run("ssm delete error is best effort", func(t *testing.T) {
		ec2 := &fakeEC2{
			instances: []awsclient.ManagedInstance{
				{ID: "i-match", JobID: "5001"},
			},
		}
		ssm := &fakeSSM{
			deleteErrFn: func(name string) error {
				return errors.New("ssm error")
			},
		}

		job := testJobRequest()
		job.Action = webhook.ActionCompleted

		p := NewProvisioner(testProvisionerConfig(), &fakeGitHub{}, ec2, ssm, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", job)
		if err != nil || res.Outcome != OutcomeTerminatedCompleted || res.Retry {
			t.Fatalf("got res=%+v err=%v", res, err)
		}
		if !reflect.DeepEqual(ec2.terminatedIDs, []string{"i-match"}) {
			t.Fatalf("got terminated %v, want [i-match]", ec2.terminatedIDs)
		}
	})

	t.Run("no-op when no active instance exists", func(t *testing.T) {
		ec2 := &fakeEC2{
			instances: []awsclient.ManagedInstance{
				{ID: "i-other", JobID: "9999"},
			},
		}
		ssm := &fakeSSM{}

		job := testJobRequest()
		job.Action = webhook.ActionCompleted

		p := NewProvisioner(testProvisionerConfig(), &fakeGitHub{}, ec2, ssm, &fakeSQS{}, discardLogger())
		res, err := p.Provision(context.Background(), "m", "r", job)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Outcome != OutcomeTerminatedCompleted || res.Retry {
			t.Fatalf("got res=%+v, want terminated_completed without retry", res)
		}
		if len(ec2.terminatedIDs) != 0 || len(ssm.deleted) != 0 {
			t.Fatalf("expected no ec2 terminate or ssm delete, got terminated=%v deleted=%v", ec2.terminatedIDs, ssm.deleted)
		}
	})
}

func TestIsARMInstanceType(t *testing.T) {
	cases := []struct {
		instanceType string
		want         bool
	}{
		{"a1.medium", true},
		{"t4g.nano", true},
		{"t9g.small", true},
		{"t9g.micro", true},
		{"c6g.large", true},
		{"c6gd.xlarge", true},
		{"c6gn.2xlarge", true},
		{"c7g.large", true},
		{"c7gd.large", true},
		{"c7gn.large", true},
		{"c8g.large", true},
		{"c8gd.large", true},
		{"c8gn.large", true},
		{"m6g.large", true},
		{"m6gd.large", true},
		{"m7g.large", true},
		{"m7gd.large", true},
		{"m8g.large", true},
		{"m8gd.large", true},
		{"r6g.large", true},
		{"r6gd.large", true},
		{"r7g.large", true},
		{"r7gd.large", true},
		{"r8g.large", true},
		{"r8gd.large", true},
		{"im4gn.large", true},
		{"is4gen.medium", true},
		{"x2gd.medium", true},
		{"hpc7g.4xlarge", true},
		{"t3.medium", false},
		{"t3a.small", false},
		{"t8i.small", false},
		{"m7i-flex.large", false},
		{"c7i-flex.large", false},
		{"c6i.large", false},
		{"c7a.large", false},
		{"m6i.large", false},
		{"r7i.xlarge", false},
		{"g5g.xlarge", false},
	}

	for _, tc := range cases {
		if got := isARMInstanceType(tc.instanceType); got != tc.want {
			t.Errorf("isARMInstanceType(%q) = %v, want %v", tc.instanceType, got, tc.want)
		}
	}
}

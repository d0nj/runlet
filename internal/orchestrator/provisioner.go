package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/d0nj/runlet/internal/awsclient"
	"github.com/d0nj/runlet/internal/config"
	"github.com/d0nj/runlet/internal/github"
	"github.com/d0nj/runlet/internal/webhook"
)

type ProvisionOutcome string

const (
	OutcomeLaunched                  ProvisionOutcome = "launched"
	OutcomeSkippedDuplicate          ProvisionOutcome = "skipped_duplicate"
	OutcomeSkippedNotQueued          ProvisionOutcome = "skipped_not_queued"
	OutcomeSkippedUnknownPool        ProvisionOutcome = "skipped_unknown_pool"
	OutcomeSkippedDisallowedInstance ProvisionOutcome = "skipped_disallowed_instance"
	OutcomeSkippedArchMismatch       ProvisionOutcome = "skipped_arch_mismatch"
	OutcomeDeferredCapacity          ProvisionOutcome = "deferred_capacity"
	OutcomeTerminatedCompleted       ProvisionOutcome = "terminated_completed"
)

type GitHubService interface {
	CreateInstallationToken(ctx context.Context, installationID int64, repo string) (string, error)
	GetWorkflowJob(ctx context.Context, token, owner, repo string, jobID int64) (github.JobStatus, error)
	GenerateJITConfig(ctx context.Context, token string, req github.JITConfigRequest) (github.JITConfig, error)
	DeleteRunner(ctx context.Context, token, owner, repo string, runnerID int64) error
}

type EC2Service interface {
	ListManagedInstances(ctx context.Context) ([]awsclient.ManagedInstance, error)
	LaunchInstance(ctx context.Context, params awsclient.LaunchParams) (string, error)
	TerminateInstances(ctx context.Context, instanceIDs []string) error
}

type SSMService interface {
	PutJITConfig(ctx context.Context, name, value, kmsKeyID, ownerUserID string, expiresAt time.Time) error
	DeleteParameter(ctx context.Context, name string) error
}

type SQSService interface {
	ChangeVisibility(ctx context.Context, queueURL, receiptHandle string, timeout time.Duration) error
}

type ProvisionResult struct {
	Outcome    ProvisionOutcome
	InstanceID string
	RunnerID   int64
	Retry      bool
}

type Provisioner struct {
	cfg    config.ProvisionerConfig
	gh     GitHubService
	ec2    EC2Service
	ssm    SSMService
	sqs    SQSService
	logger *slog.Logger
	now    func() time.Time
}

func NewProvisioner(
	cfg config.ProvisionerConfig,
	gh GitHubService,
	ec2 EC2Service,
	ssm SSMService,
	sqs SQSService,
	logger *slog.Logger,
) *Provisioner {
	if logger == nil {
		logger = slog.Default()
	}
	return &Provisioner{
		cfg:    cfg,
		gh:     gh,
		ec2:    ec2,
		ssm:    ssm,
		sqs:    sqs,
		logger: logger,
		now:    time.Now,
	}
}

func (p *Provisioner) Provision(ctx context.Context, messageID, receiptHandle string, job *webhook.JobRequest) (ProvisionResult, error) {
	if job == nil {
		return ProvisionResult{}, errors.New("job request is nil")
	}

	if job.Action == webhook.ActionCompleted {
		return p.terminateCompleted(ctx, job.JobID)
	}

	launchTemplateID, ok := lookupPoolValue(p.cfg.PoolTemplates, job.Pool)
	if !ok {
		p.logger.Warn("unknown runner pool", "pool", job.Pool, "job_id", job.JobID)
		return ProvisionResult{Outcome: OutcomeSkippedUnknownPool}, nil
	}

	effectiveInstanceType := job.InstanceType
	if effectiveInstanceType != "" {
		if !p.isAllowedInstanceType(effectiveInstanceType) {
			p.logger.Warn("disallowed runner instance type", "pool", job.Pool, "instance_type", effectiveInstanceType, "job_id", job.JobID)
			return ProvisionResult{Outcome: OutcomeSkippedDisallowedInstance}, nil
		}
		if isARMInstanceType(effectiveInstanceType) != isARMPool(job.Pool, p.cfg.PoolInstanceTypes) {
			p.logger.Warn("runner instance type architecture mismatch", "pool", job.Pool, "instance_type", effectiveInstanceType, "job_id", job.JobID)
			return ProvisionResult{Outcome: OutcomeSkippedArchMismatch}, nil
		}
	} else {
		effectiveInstanceType, _ = lookupPoolValue(p.cfg.PoolInstanceTypes, job.Pool)
	}

	standardCPUCredits := p.cfg.StandardCPUCredits && strings.HasPrefix(strings.ToLower(effectiveInstanceType), "t")
	effectiveSpot := p.cfg.EnableSpot
	if job.Spot != nil {
		effectiveSpot = *job.Spot
	}

	active, err := p.ec2.ListManagedInstances(ctx)
	if err != nil {
		return ProvisionResult{Retry: true}, err
	}

	jobIDStr := strconv.FormatInt(job.JobID, 10)
	for _, inst := range active {
		if inst.JobID == jobIDStr {
			p.logger.Info("skipping duplicate job with active runner", "job_id", job.JobID, "instance_id", inst.ID)
			return ProvisionResult{Outcome: OutcomeSkippedDuplicate, InstanceID: inst.ID}, nil
		}
	}

	if len(active) >= p.cfg.MaxConcurrentRunners {
		p.deferMessage(ctx, receiptHandle, "max concurrent runners reached", job.JobID, len(active))
		return ProvisionResult{Outcome: OutcomeDeferredCapacity, Retry: true}, nil
	}

	token, err := p.gh.CreateInstallationToken(ctx, job.InstallationID, job.Repo)
	if err != nil {
		return ProvisionResult{Retry: true}, err
	}

	status, err := p.gh.GetWorkflowJob(ctx, token, job.Owner, job.Repo, job.JobID)
	if err != nil {
		var apiErr *github.APIError
		if errors.As(err, &apiErr) && apiErr.IsNotFound() {
			p.logger.Info("skipping missing workflow job", "job_id", job.JobID)
			return ProvisionResult{Outcome: OutcomeSkippedNotQueued}, nil
		}
		return ProvisionResult{Retry: true}, err
	}
	if status.Status != webhook.ActionQueued {
		p.logger.Info("skipping non-queued workflow job", "job_id", job.JobID, "status", status.Status)
		return ProvisionResult{Outcome: OutcomeSkippedNotQueued}, nil
	}

	expiresAt := p.now().UTC().Add(p.cfg.RunnerTTL)
	instanceID, capacityExhausted, err := p.launchWithFallback(ctx, messageID, launchTemplateID, job, expiresAt, standardCPUCredits, effectiveSpot)
	if err != nil {
		return ProvisionResult{Retry: true}, err
	}
	if capacityExhausted {
		p.deferMessage(ctx, receiptHandle, "ec2 capacity exhausted", job.JobID, len(active))
		return ProvisionResult{Outcome: OutcomeDeferredCapacity, Retry: true}, nil
	}

	jit, err := p.gh.GenerateJITConfig(ctx, token, github.JITConfigRequest{
		Owner:         job.Owner,
		Repo:          job.Repo,
		RunnerName:    "runlet-" + instanceID,
		RunnerGroupID: p.cfg.RunnerGroupID,
		Labels:        normalizedLabels(job.Labels, job.Pool),
		WorkFolder:    "_work",
	})
	if err != nil {
		p.rollbackEC2(ctx, instanceID, err)
		return ProvisionResult{Retry: true}, err
	}

	paramName := fmt.Sprintf("%s/%s", p.cfg.JITParamPrefix, instanceID)
	ownerUserID := fmt.Sprintf("%s:%s", p.cfg.RunnerRoleUniqueID, instanceID)
	if err := p.ssm.PutJITConfig(ctx, paramName, jit.EncodedConfig, p.cfg.KMSKeyID, ownerUserID, expiresAt); err != nil {
		p.rollbackRunnerAndEC2(ctx, token, job, jit.RunnerID, instanceID, err)
		return ProvisionResult{Retry: true}, err
	}

	p.logger.Info("provisioned ephemeral runner",
		"job_id", job.JobID,
		"pool", job.Pool,
		"instance_id", instanceID,
		"runner_id", jit.RunnerID,
	)

	return ProvisionResult{
		Outcome:    OutcomeLaunched,
		InstanceID: instanceID,
		RunnerID:   jit.RunnerID,
	}, nil
}

func (p *Provisioner) terminateCompleted(ctx context.Context, jobID int64) (ProvisionResult, error) {
	active, err := p.ec2.ListManagedInstances(ctx)
	if err != nil {
		return ProvisionResult{Retry: true}, err
	}

	jobIDStr := strconv.FormatInt(jobID, 10)
	var matchedIDs []string
	for _, inst := range active {
		if inst.JobID == jobIDStr {
			matchedIDs = append(matchedIDs, inst.ID)
		}
	}

	if len(matchedIDs) > 0 {
		if err := p.ec2.TerminateInstances(ctx, matchedIDs); err != nil {
			return ProvisionResult{Retry: true}, err
		}
		for _, id := range matchedIDs {
			paramName := fmt.Sprintf("%s/%s", p.cfg.JITParamPrefix, id)
			if err := p.ssm.DeleteParameter(ctx, paramName); err != nil {
				p.logger.Warn("failed deleting jit parameter for completed job", "job_id", jobID, "instance_id", id, "parameter", paramName, "error", err)
			}
		}
		p.logger.Info("terminated instances for completed job", "job_id", jobID, "instance_ids", matchedIDs)
	}

	return ProvisionResult{Outcome: OutcomeTerminatedCompleted}, nil
}

func lookupPoolValue(values map[string]string, pool string) (string, bool) {
	if val, ok := values[pool]; ok {
		return val, true
	}
	for k, val := range values {
		if strings.EqualFold(k, pool) {
			return val, true
		}
	}
	return "", false
}

func (p *Provisioner) isAllowedInstanceType(instanceType string) bool {
	for _, allowed := range p.cfg.AllowedInstanceTypes {
		if strings.EqualFold(strings.TrimSpace(allowed), instanceType) {
			return true
		}
	}
	return false
}

func isARMPool(pool string, poolInstanceTypes map[string]string) bool {
	if instType, ok := lookupPoolValue(poolInstanceTypes, pool); ok {
		return isARMInstanceType(instType)
	}
	return strings.HasSuffix(strings.ToLower(pool), "-arm64")
}

func isARMInstanceType(instanceType string) bool {
	family, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(instanceType)), ".")
	switch family {
	case "a1", "t4g", "t9g", "im4gn", "is4gen", "x2gd", "hpc7g":
		return true
	}
	if len(family) >= 3 &&
		(family[0] == 'c' || family[0] == 'm' || family[0] == 'r') &&
		family[1] >= '6' && family[1] <= '9' &&
		family[2] == 'g' {
		return true
	}
	return false
}

func (p *Provisioner) launchWithFallback(
	ctx context.Context,
	messageID string,
	launchTemplateID string,
	job *webhook.JobRequest,
	expiresAt time.Time,
	standardCPUCredits bool,
	effectiveSpot bool,
) (string, bool, error) {
	type attempt struct {
		spot bool
		mode string
	}

	attempts := make([]attempt, 0, 2)
	if effectiveSpot {
		attempts = append(attempts, attempt{spot: true, mode: "s"})
	}
	attempts = append(attempts, attempt{spot: false, mode: "o"})

	repoSlug := job.Owner + "/" + job.Repo
	for _, a := range attempts {
		for idx, subnetID := range p.cfg.SubnetIDs {
			instanceID, err := p.ec2.LaunchInstance(ctx, awsclient.LaunchParams{
				LaunchTemplateID:   launchTemplateID,
				SubnetID:           subnetID,
				ClientToken:        buildClientToken(messageID, a.mode, idx),
				JobID:              job.JobID,
				Pool:               job.Pool,
				Repo:               repoSlug,
				ExpiresAt:          expiresAt,
				Spot:               a.spot,
				InstanceType:       job.InstanceType,
				StandardCPUCredits: standardCPUCredits,
			})
			if err == nil {
				return instanceID, false, nil
			}
			if !awsclient.IsCapacityError(err) {
				return "", false, err
			}
			p.logger.Warn("ec2 capacity unavailable, trying next target",
				"subnet_id", subnetID,
				"spot", a.spot,
				"job_id", job.JobID,
				"error", err,
			)
		}
	}
	return "", true, nil
}

func (p *Provisioner) deferMessage(ctx context.Context, receiptHandle, reason string, jobID int64, activeCount int) {
	p.logger.Warn(reason, "job_id", jobID, "active_runners", activeCount, "backoff", p.cfg.CapacityBackoff)
	if strings.TrimSpace(receiptHandle) == "" || p.sqs == nil {
		return
	}
	if err := p.sqs.ChangeVisibility(ctx, p.cfg.QueueURL, receiptHandle, p.cfg.CapacityBackoff); err != nil {
		p.logger.Warn("failed to extend sqs visibility timeout", "job_id", jobID, "error", err)
	}
}

func (p *Provisioner) rollbackEC2(ctx context.Context, instanceID string, cause error) {
	if err := p.ec2.TerminateInstances(ctx, []string{instanceID}); err != nil {
		p.logger.Error("rollback terminate instance failed", "instance_id", instanceID, "cause", cause, "error", err)
	}
}

func (p *Provisioner) rollbackRunnerAndEC2(
	ctx context.Context,
	token string,
	job *webhook.JobRequest,
	runnerID int64,
	instanceID string,
	cause error,
) {
	if err := p.gh.DeleteRunner(ctx, token, job.Owner, job.Repo, runnerID); err != nil {
		p.logger.Error("rollback delete runner failed", "runner_id", runnerID, "cause", cause, "error", err)
	}
	p.rollbackEC2(ctx, instanceID, cause)
}

func buildClientToken(messageID, mode string, idx int) string {
	suffix := fmt.Sprintf("-%s%d", mode, idx)
	if len(messageID) > 0 && len(messageID)+len(suffix) <= 64 {
		return messageID + suffix
	}
	sum := sha256.Sum256([]byte(messageID))
	return hex.EncodeToString(sum[:20]) + suffix
}

func normalizedLabels(jobLabels []string, pool string) []string {
	out := make([]string, 0, len(jobLabels)+1)
	seen := make(map[string]struct{}, len(jobLabels)+1)
	addLabel := func(label string) {
		trimmed := strings.TrimSpace(label)
		if trimmed == "" {
			return
		}
		lower := strings.ToLower(trimmed)
		if _, exists := seen[lower]; exists {
			return
		}
		seen[lower] = struct{}{}
		out = append(out, trimmed)
	}

	for _, label := range jobLabels {
		addLabel(label)
	}
	addLabel(pool)
	return out
}

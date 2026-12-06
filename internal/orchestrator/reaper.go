package orchestrator

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/d0nj/runlet/internal/awsclient"
	"github.com/d0nj/runlet/internal/config"
)

type ReaperEC2 interface {
	ListManagedInstances(ctx context.Context) ([]awsclient.ManagedInstance, error)
	TerminateInstances(ctx context.Context, instanceIDs []string) error
}

type ReaperSSM interface {
	ListJITParameters(ctx context.Context, prefix string) ([]awsclient.SSMParameter, error)
	DeleteParameter(ctx context.Context, name string) error
}

type SweepResult struct {
	TerminatedInstances []string
	DeletedParameters   []string
}

type Reaper struct {
	cfg    config.ReaperConfig
	ec2    ReaperEC2
	ssm    ReaperSSM
	logger *slog.Logger
	now    func() time.Time
}

func NewReaper(cfg config.ReaperConfig, ec2 ReaperEC2, ssm ReaperSSM, logger *slog.Logger) *Reaper {
	if logger == nil {
		logger = slog.Default()
	}
	return &Reaper{
		cfg:    cfg,
		ec2:    ec2,
		ssm:    ssm,
		logger: logger,
		now:    time.Now,
	}
}

func (r *Reaper) Sweep(ctx context.Context) (SweepResult, error) {
	now := r.now().UTC()
	var result SweepResult

	terminated, ec2Err := r.sweepInstances(ctx, now)
	result.TerminatedInstances = terminated

	deleted, ssmErr := r.sweepParameters(ctx, now)
	result.DeletedParameters = deleted

	return result, errors.Join(ec2Err, ssmErr)
}

func (r *Reaper) sweepInstances(ctx context.Context, now time.Time) ([]string, error) {
	instances, err := r.ec2.ListManagedInstances(ctx)
	if err != nil {
		return nil, err
	}

	var expired []string
	for _, inst := range instances {
		expiredByTag := inst.HasExpiresAt && !now.Before(inst.ExpiresAt)
		expiredByHardTTL := !inst.LaunchTime.IsZero() && now.Sub(inst.LaunchTime) >= r.cfg.HardTTL
		if expiredByTag || expiredByHardTTL {
			expired = append(expired, inst.ID)
		}
	}

	if len(expired) == 0 {
		return nil, nil
	}

	if err := r.ec2.TerminateInstances(ctx, expired); err != nil {
		return nil, err
	}
	r.logger.Info("terminated expired runners", "instance_ids", expired)
	return expired, nil
}

func (r *Reaper) sweepParameters(ctx context.Context, now time.Time) ([]string, error) {
	params, err := r.ssm.ListJITParameters(ctx, r.cfg.JITParamPrefix)
	if err != nil {
		return nil, err
	}

	var deleted []string
	var errs []error
	for _, param := range params {
		if param.LastModified.IsZero() || now.Sub(param.LastModified) < r.cfg.JITParamMaxAge {
			continue
		}
		if err := r.ssm.DeleteParameter(ctx, param.Name); err != nil {
			errs = append(errs, err)
			continue
		}
		deleted = append(deleted, param.Name)
	}

	if len(deleted) > 0 {
		r.logger.Info("deleted stale jit parameters", "parameters", deleted)
	}
	return deleted, errors.Join(errs...)
}

package webhook

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	EventWorkflowJob = "workflow_job"
	ActionQueued     = "queued"
	ActionCompleted  = "completed"
)

var (
	ErrAmbiguousPool    = errors.New("workflow job matches multiple runner pools")
	ErrInvalidPayload   = errors.New("invalid webhook payload")
	instanceTypePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*\.[a-z0-9]+$`)
)

type WorkflowJobEvent struct {
	Action       string       `json:"action"`
	WorkflowJob  WorkflowJob  `json:"workflow_job"`
	Repository   Repository   `json:"repository"`
	Installation Installation `json:"installation"`
}

type WorkflowJob struct {
	ID     int64    `json:"id"`
	RunID  int64    `json:"run_id"`
	Name   string   `json:"name"`
	Labels []string `json:"labels"`
}

type Repository struct {
	Name  string `json:"name"`
	Owner Owner  `json:"owner"`
}

type Owner struct {
	Login string `json:"login"`
}

type Installation struct {
	ID int64 `json:"id"`
}

type JobRequest struct {
	Action         string   `json:"action,omitempty"`
	DeliveryID     string   `json:"delivery_id"`
	InstallationID int64    `json:"installation_id"`
	Owner          string   `json:"owner"`
	Repo           string   `json:"repo"`
	JobID          int64    `json:"job_id"`
	RunID          int64    `json:"run_id"`
	JobName        string   `json:"job_name"`
	Pool           string   `json:"pool"`
	InstanceType   string   `json:"instance_type,omitempty"`
	Spot           *bool    `json:"spot,omitempty"`
	Labels         []string `json:"labels"`
}

func (r JobRequest) DeduplicationID() string {
	action := r.Action
	if action == "" {
		action = ActionQueued
	}
	return fmt.Sprintf("job-%d-%s", r.JobID, action)
}

func (r JobRequest) MessageGroupID() string {
	return fmt.Sprintf("job-%d", r.JobID)
}

func ParseWorkflowJob(eventType, deliveryID string, body []byte, poolLabels []string) (*JobRequest, string, error) {
	if eventType != EventWorkflowJob {
		return nil, "ignored event: " + eventType, nil
	}

	var event WorkflowJobEvent
	if err := json.Unmarshal(body, &event); err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidPayload, err)
	}

	if event.Action != ActionQueued && event.Action != ActionCompleted {
		return nil, "ignored action: " + event.Action, nil
	}

	parsed, matched, err := resolveJobLabels(event.WorkflowJob.Labels, poolLabels)
	if err != nil {
		return nil, "", err
	}
	if !matched {
		return nil, "no matching pool label", nil
	}

	if err := validateEvent(event); err != nil {
		return nil, "", err
	}

	return &JobRequest{
		Action:         event.Action,
		DeliveryID:     deliveryID,
		InstallationID: event.Installation.ID,
		Owner:          event.Repository.Owner.Login,
		Repo:           event.Repository.Name,
		JobID:          event.WorkflowJob.ID,
		RunID:          event.WorkflowJob.RunID,
		JobName:        event.WorkflowJob.Name,
		Pool:           parsed.pool,
		InstanceType:   parsed.instanceType,
		Spot:           parsed.spot,
		Labels:         slices.Clone(event.WorkflowJob.Labels),
	}, "", nil
}

type parsedLabels struct {
	pool         string
	instanceType string
	spot         *bool
}

func resolveJobLabels(jobLabels, poolLabels []string) (parsedLabels, bool, error) {
	canonicalByLower := make(map[string]string, len(poolLabels))
	for _, pool := range poolLabels {
		canonicalByLower[strings.ToLower(pool)] = pool
	}

	matched := make(map[string]struct{}, 1)
	var selectedPool string
	hasRunlet := false
	for _, label := range jobLabels {
		trimmed := strings.TrimSpace(label)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if lower == "runlet" {
			hasRunlet = true
		}
		canonical, ok := canonicalByLower[lower]
		if !ok {
			continue
		}
		if _, seen := matched[canonical]; seen {
			continue
		}
		matched[canonical] = struct{}{}
		selectedPool = canonical
	}

	if len(matched) > 1 {
		return parsedLabels{}, false, ErrAmbiguousPool
	}
	if len(matched) == 0 && !hasRunlet {
		return parsedLabels{}, false, nil
	}

	var arch string
	var instanceType string
	var spot *bool
	for _, label := range jobLabels {
		trimmed := strings.TrimSpace(label)
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		lowerKey := strings.ToLower(strings.TrimSpace(key))
		cleanVal := strings.TrimSpace(val)
		switch lowerKey {
		case "arch":
			normArch, valid := normalizeArch(cleanVal)
			if !valid {
				return parsedLabels{}, false, fmt.Errorf("%w: unknown arch %q", ErrInvalidPayload, cleanVal)
			}
			if arch != "" && arch != normArch {
				return parsedLabels{}, false, fmt.Errorf("%w: conflicting arch labels %q and %q", ErrInvalidPayload, arch, normArch)
			}
			arch = normArch
		case "instance":
			inst := strings.ToLower(cleanVal)
			if !instanceTypePattern.MatchString(inst) {
				return parsedLabels{}, false, fmt.Errorf("%w: invalid instance type %q", ErrInvalidPayload, cleanVal)
			}
			if instanceType != "" && instanceType != inst {
				return parsedLabels{}, false, fmt.Errorf("%w: conflicting instance labels %q and %q", ErrInvalidPayload, instanceType, inst)
			}
			instanceType = inst
		case "spot":
			parsedSpot, err := strconv.ParseBool(cleanVal)
			if err != nil {
				return parsedLabels{}, false, fmt.Errorf("%w: invalid spot value %q", ErrInvalidPayload, cleanVal)
			}
			if spot != nil && *spot != parsedSpot {
				return parsedLabels{}, false, fmt.Errorf("%w: conflicting spot labels", ErrInvalidPayload)
			}
			if spot == nil {
				spotCopy := parsedSpot
				spot = &spotCopy
			}
		}
	}

	if len(matched) == 1 {
		if arch != "" && isARMPoolLabel(selectedPool) != (arch == "arm64") {
			return parsedLabels{}, false, fmt.Errorf("%w: pool %q incompatible with arch %q", ErrInvalidPayload, selectedPool, arch)
		}
		return parsedLabels{
			pool:         selectedPool,
			instanceType: instanceType,
			spot:         spot,
		}, true, nil
	}

	wantARM := arch == "arm64"
	resolvedPool := ""
	for _, pool := range poolLabels {
		if isARMPoolLabel(pool) == wantARM {
			resolvedPool = pool
			break
		}
	}
	if resolvedPool == "" {
		return parsedLabels{}, false, nil
	}

	return parsedLabels{
		pool:         resolvedPool,
		instanceType: instanceType,
		spot:         spot,
	}, true, nil
}

func normalizeArch(raw string) (string, bool) {
	switch strings.ToLower(raw) {
	case "x64", "amd64", "x86_64":
		return "x64", true
	case "arm64", "aarch64":
		return "arm64", true
	default:
		return "", false
	}
}

func isARMPoolLabel(pool string) bool {
	return strings.HasSuffix(strings.ToLower(pool), "-arm64")
}

func validateEvent(event WorkflowJobEvent) error {
	if event.WorkflowJob.ID <= 0 {
		return fmt.Errorf("%w: workflow_job.id must be positive", ErrInvalidPayload)
	}
	if event.Installation.ID <= 0 {
		return fmt.Errorf("%w: installation.id must be positive", ErrInvalidPayload)
	}
	if strings.TrimSpace(event.Repository.Owner.Login) == "" {
		return fmt.Errorf("%w: repository.owner.login is required", ErrInvalidPayload)
	}
	if strings.TrimSpace(event.Repository.Name) == "" {
		return fmt.Errorf("%w: repository.name is required", ErrInvalidPayload)
	}
	return nil
}

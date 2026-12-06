package webhook

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	EventWorkflowJob = "workflow_job"
	ActionQueued     = "queued"
)

var (
	ErrAmbiguousPool  = errors.New("workflow job matches multiple runner pools")
	ErrInvalidPayload = errors.New("invalid webhook payload")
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
	DeliveryID     string   `json:"delivery_id"`
	InstallationID int64    `json:"installation_id"`
	Owner          string   `json:"owner"`
	Repo           string   `json:"repo"`
	JobID          int64    `json:"job_id"`
	RunID          int64    `json:"run_id"`
	JobName        string   `json:"job_name"`
	Pool           string   `json:"pool"`
	Labels         []string `json:"labels"`
}

func (r JobRequest) DeduplicationID() string {
	return fmt.Sprintf("job-%d", r.JobID)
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

	if event.Action != ActionQueued {
		return nil, "ignored action: " + event.Action, nil
	}

	pool, matched, err := matchPool(event.WorkflowJob.Labels, poolLabels)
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
		DeliveryID:     deliveryID,
		InstallationID: event.Installation.ID,
		Owner:          event.Repository.Owner.Login,
		Repo:           event.Repository.Name,
		JobID:          event.WorkflowJob.ID,
		RunID:          event.WorkflowJob.RunID,
		JobName:        event.WorkflowJob.Name,
		Pool:           pool,
		Labels:         slices.Clone(event.WorkflowJob.Labels),
	}, "", nil
}

func matchPool(jobLabels, poolLabels []string) (string, bool, error) {
	canonicalByLower := make(map[string]string, len(poolLabels))
	for _, pool := range poolLabels {
		canonicalByLower[strings.ToLower(pool)] = pool
	}

	matched := make(map[string]struct{}, 1)
	var selectedPool string
	for _, label := range jobLabels {
		canonical, ok := canonicalByLower[strings.ToLower(strings.TrimSpace(label))]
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
		return "", false, ErrAmbiguousPool
	}
	if len(matched) == 0 {
		return "", false, nil
	}
	return selectedPool, true, nil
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

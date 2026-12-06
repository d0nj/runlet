package github

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	apiVersion         = "2022-11-28"
	userAgent          = "runlet"
	defaultHTTPTimeout = 10 * time.Second
	maxErrorBodyBytes  = 4096
)

type APIError struct {
	StatusCode int
	Method     string
	Path       string
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("github API %s %s failed with status %d: %s", e.Method, e.Path, e.StatusCode, e.Message)
}

func (e *APIError) IsNotFound() bool {
	return e.StatusCode == http.StatusNotFound
}

func (e *APIError) IsRetryable() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= http.StatusInternalServerError
}

type JobStatus struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

type JITConfig struct {
	RunnerID      int64
	RunnerName    string
	EncodedConfig string
}

type JITConfigRequest struct {
	Owner         string
	Repo          string
	RunnerName    string
	RunnerGroupID int64
	Labels        []string
	WorkFolder    string
}

type Client struct {
	baseURL    string
	appID      int64
	privateKey *rsa.PrivateKey
	scope      string
	httpClient *http.Client
	now        func() time.Time
}

func NewClient(baseURL string, appID int64, privateKey *rsa.PrivateKey, scope string, httpClient *http.Client) (*Client, error) {
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmedBase == "" {
		return nil, errors.New("baseURL is required")
	}
	if appID <= 0 {
		return nil, fmt.Errorf("appID must be positive, got %d", appID)
	}
	if privateKey == nil {
		return nil, errors.New("privateKey is required")
	}
	if scope != "repo" && scope != "org" {
		return nil, fmt.Errorf("scope must be \"repo\" or \"org\", got %q", scope)
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}

	return &Client{
		baseURL:    trimmedBase,
		appID:      appID,
		privateKey: privateKey,
		scope:      scope,
		httpClient: httpClient,
		now:        time.Now,
	}, nil
}

func (c *Client) CreateInstallationToken(ctx context.Context, installationID int64, repo string) (string, error) {
	if installationID <= 0 {
		return "", fmt.Errorf("installationID must be positive, got %d", installationID)
	}

	jwtToken, err := SignAppJWT(c.appID, c.privateKey, c.now())
	if err != nil {
		return "", err
	}

	var reqBody any
	if c.scope == "repo" && strings.TrimSpace(repo) != "" {
		reqBody = struct {
			Repositories []string `json:"repositories"`
		}{
			Repositories: []string{strings.TrimSpace(repo)},
		}
	}

	var resp struct {
		Token string `json:"token"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installationID)
	if err := c.doJSON(ctx, http.MethodPost, path, jwtToken, reqBody, &resp); err != nil {
		return "", err
	}
	if strings.TrimSpace(resp.Token) == "" {
		return "", errors.New("github API returned empty installation token")
	}
	return resp.Token, nil
}

func (c *Client) GetWorkflowJob(ctx context.Context, token, owner, repo string, jobID int64) (JobStatus, error) {
	if strings.TrimSpace(token) == "" {
		return JobStatus{}, errors.New("token is required")
	}
	if strings.TrimSpace(owner) == "" || strings.TrimSpace(repo) == "" {
		return JobStatus{}, errors.New("owner and repo are required")
	}
	if jobID <= 0 {
		return JobStatus{}, fmt.Errorf("jobID must be positive, got %d", jobID)
	}

	path := fmt.Sprintf("/repos/%s/%s/actions/jobs/%d", url.PathEscape(owner), url.PathEscape(repo), jobID)
	var status JobStatus
	if err := c.doJSON(ctx, http.MethodGet, path, token, nil, &status); err != nil {
		return JobStatus{}, err
	}
	return status, nil
}

func (c *Client) GenerateJITConfig(ctx context.Context, token string, req JITConfigRequest) (JITConfig, error) {
	if strings.TrimSpace(token) == "" {
		return JITConfig{}, errors.New("token is required")
	}
	if strings.TrimSpace(req.Owner) == "" {
		return JITConfig{}, errors.New("owner is required")
	}
	if c.scope == "repo" && strings.TrimSpace(req.Repo) == "" {
		return JITConfig{}, errors.New("repo is required for repo-scoped runner")
	}
	if strings.TrimSpace(req.RunnerName) == "" {
		return JITConfig{}, errors.New("runner name is required")
	}
	if req.RunnerGroupID <= 0 {
		return JITConfig{}, fmt.Errorf("runner group ID must be positive, got %d", req.RunnerGroupID)
	}
	if len(req.Labels) == 0 {
		return JITConfig{}, errors.New("at least one runner label is required")
	}

	workFolder := strings.TrimSpace(req.WorkFolder)
	if workFolder == "" {
		workFolder = "_work"
	}

	var path string
	if c.scope == "org" {
		path = fmt.Sprintf("/orgs/%s/actions/runners/generate-jitconfig", url.PathEscape(req.Owner))
	} else {
		path = fmt.Sprintf("/repos/%s/%s/actions/runners/generate-jitconfig", url.PathEscape(req.Owner), url.PathEscape(req.Repo))
	}

	payload := struct {
		Name          string   `json:"name"`
		RunnerGroupID int64    `json:"runner_group_id"`
		Labels        []string `json:"labels"`
		WorkFolder    string   `json:"work_folder"`
	}{
		Name:          req.RunnerName,
		RunnerGroupID: req.RunnerGroupID,
		Labels:        req.Labels,
		WorkFolder:    workFolder,
	}

	var resp struct {
		Runner struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"runner"`
		EncodedJITConfig string `json:"encoded_jit_config"`
	}
	if err := c.doJSON(ctx, http.MethodPost, path, token, payload, &resp); err != nil {
		return JITConfig{}, err
	}
	if resp.Runner.ID <= 0 || strings.TrimSpace(resp.EncodedJITConfig) == "" {
		return JITConfig{}, errors.New("github API returned incomplete JIT runner configuration")
	}

	return JITConfig{
		RunnerID:      resp.Runner.ID,
		RunnerName:    resp.Runner.Name,
		EncodedConfig: resp.EncodedJITConfig,
	}, nil
}

func (c *Client) DeleteRunner(ctx context.Context, token, owner, repo string, runnerID int64) error {
	if strings.TrimSpace(token) == "" {
		return errors.New("token is required")
	}
	if strings.TrimSpace(owner) == "" {
		return errors.New("owner is required")
	}
	if c.scope == "repo" && strings.TrimSpace(repo) == "" {
		return errors.New("repo is required for repo-scoped runner")
	}
	if runnerID <= 0 {
		return fmt.Errorf("runnerID must be positive, got %d", runnerID)
	}

	var path string
	if c.scope == "org" {
		path = fmt.Sprintf("/orgs/%s/actions/runners/%d", url.PathEscape(owner), runnerID)
	} else {
		path = fmt.Sprintf("/repos/%s/%s/actions/runners/%d", url.PathEscape(owner), url.PathEscape(repo), runnerID)
	}

	err := c.doJSON(ctx, http.MethodDelete, path, token, nil, nil)
	if err == nil {
		return nil
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.IsNotFound() {
		return nil
	}
	return err
}

func (c *Client) doJSON(ctx context.Context, method, path, bearerToken string, reqBody, respOut any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		encoded, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("marshal request %s %s: %w", method, path, err)
		}
		bodyReader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return fmt.Errorf("build request %s %s: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Authorization", "Bearer "+bearerToken)
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("execute request %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return &APIError{
			StatusCode: resp.StatusCode,
			Method:     method,
			Path:       path,
			Message:    readErrorMessage(resp.StatusCode, resp.Body),
		}
	}

	if respOut == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes))
		return nil
	}

	if err := json.NewDecoder(resp.Body).Decode(respOut); err != nil {
		return fmt.Errorf("decode response %s %s: %w", method, path, err)
	}
	return nil
}

func readErrorMessage(statusCode int, body io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(body, maxErrorBodyBytes))
	if err != nil {
		return http.StatusText(statusCode)
	}
	var payload struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &payload); err == nil && strings.TrimSpace(payload.Message) != "" {
		return payload.Message
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed != "" {
		return trimmed
	}
	return http.StatusText(statusCode)
}

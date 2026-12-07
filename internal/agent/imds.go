package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	defaultIMDSBaseURL       = "http://169.254.169.254"
	defaultIMDSHTTPTimeout   = 2 * time.Second
	defaultIMDSRetryInterval = 200 * time.Millisecond
	defaultIMDSRetryTimeout  = 20 * time.Second
	imdsTokenTTLSeconds      = "60"
	maxIMDSBodyBytes         = 1 << 20
)

var errInvalidMetadata = errors.New("invalid metadata")

type Metadata struct {
	InstanceID string
	Region     string
	UserData   string
}

type IMDSClient struct {
	BaseURL       string
	HTTPClient    *http.Client
	RetryInterval time.Duration
	RetryTimeout  time.Duration
}

func NewIMDSClient() *IMDSClient {
	return &IMDSClient{
		BaseURL:       defaultIMDSBaseURL,
		HTTPClient:    &http.Client{Timeout: defaultIMDSHTTPTimeout},
		RetryInterval: defaultIMDSRetryInterval,
		RetryTimeout:  defaultIMDSRetryTimeout,
	}
}

func (c *IMDSClient) FetchMetadata(ctx context.Context) (Metadata, error) {
	baseURL := strings.TrimRight(c.BaseURL, "/")
	if baseURL == "" {
		baseURL = defaultIMDSBaseURL
	}
	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultIMDSHTTPTimeout}
	}
	retryInterval := c.RetryInterval
	if retryInterval <= 0 {
		retryInterval = defaultIMDSRetryInterval
	}
	retryTimeout := c.RetryTimeout
	if retryTimeout <= 0 {
		retryTimeout = defaultIMDSRetryTimeout
	}

	deadline := time.Now().Add(retryTimeout)
	var lastErr error

	for {
		meta, err := c.fetchOnce(ctx, client, baseURL)
		if err == nil {
			return meta, nil
		}
		if errors.Is(err, errInvalidMetadata) || ctx.Err() != nil {
			return Metadata{}, err
		}
		lastErr = err

		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		wait := retryInterval
		if remaining < wait {
			wait = remaining
		}
		if sleepErr := sleepWithContext(ctx, wait); sleepErr != nil {
			return Metadata{}, fmt.Errorf("fetch metadata interrupted: %w (last error: %v)", sleepErr, lastErr)
		}
	}

	return Metadata{}, fmt.Errorf("fetch metadata timed out after %s: %w", retryTimeout, lastErr)
}

func (c *IMDSClient) fetchOnce(ctx context.Context, client *http.Client, baseURL string) (Metadata, error) {
	token, err := c.fetchToken(ctx, client, baseURL)
	if err != nil {
		return Metadata{}, err
	}

	instanceIDRaw, status, err := c.getWithToken(ctx, client, baseURL+"/latest/meta-data/instance-id", token)
	if err != nil {
		return Metadata{}, err
	}
	if status != http.StatusOK {
		return Metadata{}, fmt.Errorf("imds instance-id returned status %d", status)
	}
	instanceID := strings.TrimSpace(instanceIDRaw)
	if instanceID == "" {
		return Metadata{}, fmt.Errorf("%w: empty instance-id", errInvalidMetadata)
	}

	regionRaw, status, err := c.getWithToken(ctx, client, baseURL+"/latest/meta-data/placement/region", token)
	if err != nil {
		return Metadata{}, err
	}
	if status != http.StatusOK {
		return Metadata{}, fmt.Errorf("imds region returned status %d", status)
	}
	region := strings.TrimSpace(regionRaw)
	if region == "" {
		return Metadata{}, fmt.Errorf("%w: empty region", errInvalidMetadata)
	}

	userData, status, err := c.getWithToken(ctx, client, baseURL+"/latest/user-data", token)
	if err != nil {
		return Metadata{}, err
	}
	if status == http.StatusNotFound {
		userData = ""
	} else if status != http.StatusOK {
		return Metadata{}, fmt.Errorf("imds user-data returned status %d", status)
	}

	return Metadata{
		InstanceID: instanceID,
		Region:     region,
		UserData:   userData,
	}, nil
}

func (c *IMDSClient) fetchToken(ctx context.Context, client *http.Client, baseURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, baseURL+"/latest/api/token", nil)
	if err != nil {
		return "", fmt.Errorf("build imds token request: %w", err)
	}
	req.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", imdsTokenTTLSeconds)

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("request imds token: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxIMDSBodyBytes))
	if err != nil {
		return "", fmt.Errorf("read imds token: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("imds token returned status %d", resp.StatusCode)
	}
	token := strings.TrimSpace(string(body))
	if token == "" {
		return "", fmt.Errorf("imds returned empty token")
	}
	return token, nil
}

func (c *IMDSClient) getWithToken(ctx context.Context, client *http.Client, url, token string) (string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", 0, fmt.Errorf("build imds request %s: %w", url, err)
	}
	req.Header.Set("X-aws-ec2-metadata-token", token)

	resp, err := client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("get %s: %w", url, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxIMDSBodyBytes))
	if err != nil {
		return "", resp.StatusCode, fmt.Errorf("read %s: %w", url, err)
	}
	return string(body), resp.StatusCode, nil
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

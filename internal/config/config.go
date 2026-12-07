package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type WebhookConfig struct {
	WebhookSecretParam string
	QueueURL           string
	PoolLabels         []string
}

type ProvisionerConfig struct {
	GitHubAppID          int64
	GitHubPrivateKeyParam string
	GitHubAPIBaseURL     string
	RunnerScope          string
	RunnerGroupID        int64
	RunnerRoleUniqueID   string
	PoolTemplates        map[string]string
	PoolInstanceTypes    map[string]string
	AllowedInstanceTypes []string
	SubnetIDs            []string
	MaxConcurrentRunners int
	RunnerTTL            time.Duration
	JITParamPrefix       string
	KMSKeyID             string
	QueueURL             string
	CapacityBackoff      time.Duration
	EnableSpot           bool
	StandardCPUCredits   bool
}

type ReaperConfig struct {
	HardTTL        time.Duration
	JITParamPrefix string
	JITParamMaxAge time.Duration
}

func LoadWebhook() (WebhookConfig, error) {
	secretParam, err := requireEnv("RUNLET_WEBHOOK_SECRET_PARAM")
	if err != nil {
		return WebhookConfig{}, err
	}

	queueURL, err := requireEnv("RUNLET_QUEUE_URL")
	if err != nil {
		return WebhookConfig{}, err
	}

	rawLabels := optionalEnv("RUNLET_POOL_LABELS", "runlet-ubuntu-24.04,runlet-ubuntu-24.04-arm64")
	poolLabels, err := parsePoolLabels(rawLabels)
	if err != nil {
		return WebhookConfig{}, err
	}

	return WebhookConfig{
		WebhookSecretParam: secretParam,
		QueueURL:           queueURL,
		PoolLabels:         poolLabels,
	}, nil
}

func LoadProvisioner() (ProvisionerConfig, error) {
	appID, err := parseInt64Env("RUNLET_GITHUB_APP_ID", 0, true, 1)
	if err != nil {
		return ProvisionerConfig{}, err
	}

	privateKeyParam, err := requireEnv("RUNLET_GITHUB_PRIVATE_KEY_PARAM")
	if err != nil {
		return ProvisionerConfig{}, err
	}

	apiBaseURL := strings.TrimRight(optionalEnv("RUNLET_GITHUB_API_BASE_URL", "https://api.github.com"), "/")
	if apiBaseURL == "" {
		return ProvisionerConfig{}, fmt.Errorf("RUNLET_GITHUB_API_BASE_URL must not be empty")
	}

	runnerScope := optionalEnv("RUNLET_RUNNER_SCOPE", "repo")
	if runnerScope != "repo" && runnerScope != "org" {
		return ProvisionerConfig{}, fmt.Errorf("RUNLET_RUNNER_SCOPE must be \"repo\" or \"org\", got %q", runnerScope)
	}

	runnerGroupID, err := parseInt64Env("RUNLET_RUNNER_GROUP_ID", 1, false, 1)
	if err != nil {
		return ProvisionerConfig{}, err
	}

	roleUniqueID, err := requireEnv("RUNLET_RUNNER_ROLE_UNIQUE_ID")
	if err != nil {
		return ProvisionerConfig{}, err
	}

	rawTemplates, err := requireEnv("RUNLET_POOL_TEMPLATES")
	if err != nil {
		return ProvisionerConfig{}, err
	}
	poolTemplates, err := parsePoolTemplates(rawTemplates)
	if err != nil {
		return ProvisionerConfig{}, err
	}

	poolInstanceTypes, err := parsePoolInstanceTypes()
	if err != nil {
		return ProvisionerConfig{}, err
	}

	allowedInstanceTypes, err := parseOptionalCSVList("RUNLET_ALLOWED_INSTANCE_TYPES")
	if err != nil {
		return ProvisionerConfig{}, err
	}

	rawSubnets, err := requireEnv("RUNLET_SUBNET_IDS")
	if err != nil {
		return ProvisionerConfig{}, err
	}
	subnetIDs, err := parseCSVList("RUNLET_SUBNET_IDS", rawSubnets)
	if err != nil {
		return ProvisionerConfig{}, err
	}

	maxRunners, err := parseIntEnv("RUNLET_MAX_CONCURRENT_RUNNERS", 5, 1)
	if err != nil {
		return ProvisionerConfig{}, err
	}

	runnerTTLMinutes, err := parseIntEnv("RUNLET_RUNNER_TTL_MINUTES", 60, 5)
	if err != nil {
		return ProvisionerConfig{}, err
	}
	if runnerTTLMinutes > 360 {
		return ProvisionerConfig{}, fmt.Errorf("RUNLET_RUNNER_TTL_MINUTES must be <= 360, got %d", runnerTTLMinutes)
	}

	jitPrefix, err := parseJITPrefix(optionalEnv("RUNLET_JIT_PARAM_PREFIX", "/runlet/jit"))
	if err != nil {
		return ProvisionerConfig{}, err
	}

	kmsKeyID := optionalEnv("RUNLET_KMS_KEY_ID", "")

	queueURL, err := requireEnv("RUNLET_QUEUE_URL")
	if err != nil {
		return ProvisionerConfig{}, err
	}

	backoffSeconds, err := parseIntEnv("RUNLET_CAPACITY_BACKOFF_SECONDS", 30, 5)
	if err != nil {
		return ProvisionerConfig{}, err
	}

	enableSpot, err := parseBoolEnv("RUNLET_ENABLE_SPOT", false)
	if err != nil {
		return ProvisionerConfig{}, err
	}

	standardCPUCredits, err := parseBoolEnv("RUNLET_T_STANDARD_CREDITS", false)
	if err != nil {
		return ProvisionerConfig{}, err
	}

	return ProvisionerConfig{
		GitHubAppID:           appID,
		GitHubPrivateKeyParam: privateKeyParam,
		GitHubAPIBaseURL:      apiBaseURL,
		RunnerScope:           runnerScope,
		RunnerGroupID:         runnerGroupID,
		RunnerRoleUniqueID:    roleUniqueID,
		PoolTemplates:         poolTemplates,
		PoolInstanceTypes:     poolInstanceTypes,
		AllowedInstanceTypes:  allowedInstanceTypes,
		SubnetIDs:             subnetIDs,
		MaxConcurrentRunners:  maxRunners,
		RunnerTTL:             time.Duration(runnerTTLMinutes) * time.Minute,
		JITParamPrefix:        jitPrefix,
		KMSKeyID:              kmsKeyID,
		QueueURL:              queueURL,
		CapacityBackoff:       time.Duration(backoffSeconds) * time.Second,
		EnableSpot:            enableSpot,
		StandardCPUCredits:    standardCPUCredits,
	}, nil
}

func LoadReaper() (ReaperConfig, error) {
	hardTTLMinutes, err := parseIntEnv("RUNLET_HARD_TTL_MINUTES", 75, 5)
	if err != nil {
		return ReaperConfig{}, err
	}

	jitPrefix, err := parseJITPrefix(optionalEnv("RUNLET_JIT_PARAM_PREFIX", "/runlet/jit"))
	if err != nil {
		return ReaperConfig{}, err
	}

	jitMaxAgeMinutes, err := parseIntEnv("RUNLET_JIT_PARAM_MAX_AGE_MINUTES", 10, 1)
	if err != nil {
		return ReaperConfig{}, err
	}

	return ReaperConfig{
		HardTTL:        time.Duration(hardTTLMinutes) * time.Minute,
		JITParamPrefix: jitPrefix,
		JITParamMaxAge: time.Duration(jitMaxAgeMinutes) * time.Minute,
	}, nil
}

func requireEnv(name string) (string, error) {
	val, ok := os.LookupEnv(name)
	if !ok {
		return "", fmt.Errorf("%s is required", name)
	}
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return "", fmt.Errorf("%s must not be empty", name)
	}
	return trimmed, nil
}

func optionalEnv(name, fallback string) string {
	val, ok := os.LookupEnv(name)
	if !ok {
		return fallback
	}
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return fallback
	}
	return trimmed
}

func parseIntEnv(name string, fallback, lowerBound int) (int, error) {
	val, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(val) == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(val))
	if err != nil {
		return 0, fmt.Errorf("%s must be a valid integer: %w", name, err)
	}
	if parsed < lowerBound {
		return 0, fmt.Errorf("%s must be >= %d, got %d", name, lowerBound, parsed)
	}
	return parsed, nil
}

func parseInt64Env(name string, fallback int64, required bool, lowerBound int64) (int64, error) {
	val, ok := os.LookupEnv(name)
	trimmed := strings.TrimSpace(val)
	if !ok || trimmed == "" {
		if required {
			return 0, fmt.Errorf("%s is required", name)
		}
		return fallback, nil
	}
	parsed, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a valid integer: %w", name, err)
	}
	if parsed < lowerBound {
		return 0, fmt.Errorf("%s must be >= %d, got %d", name, lowerBound, parsed)
	}
	return parsed, nil
}

func parseBoolEnv(name string, fallback bool) (bool, error) {
	val, ok := os.LookupEnv(name)
	trimmed := strings.TrimSpace(val)
	if !ok || trimmed == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(trimmed)
	if err != nil {
		return false, fmt.Errorf("%s must be a valid boolean: %w", name, err)
	}
	return parsed, nil
}

func parseCSVList(name, raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	items := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			return nil, fmt.Errorf("%s contains an empty entry", name)
		}
		items = append(items, trimmed)
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("%s must contain at least one value", name)
	}
	return items, nil
}

func parseOptionalCSVList(name string) ([]string, error) {
	val, ok := os.LookupEnv(name)
	trimmed := strings.TrimSpace(val)
	if !ok || trimmed == "" {
		return nil, nil
	}
	return parseCSVList(name, trimmed)
}

func parsePoolLabels(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	labels := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			return nil, fmt.Errorf("RUNLET_POOL_LABELS contains an empty entry")
		}
		lower := strings.ToLower(trimmed)
		if _, exists := seen[lower]; exists {
			return nil, fmt.Errorf("RUNLET_POOL_LABELS contains duplicate label %q", trimmed)
		}
		seen[lower] = struct{}{}
		labels = append(labels, trimmed)
	}
	if len(labels) == 0 {
		return nil, fmt.Errorf("RUNLET_POOL_LABELS must contain at least one label")
	}
	return labels, nil
}

func parsePoolTemplates(raw string) (map[string]string, error) {
	templates, err := parseKeyValueMap("RUNLET_POOL_TEMPLATES", "pool=launchTemplateID", raw)
	if err != nil {
		return nil, err
	}
	if len(templates) == 0 {
		return nil, fmt.Errorf("RUNLET_POOL_TEMPLATES must contain at least one mapping")
	}
	return templates, nil
}

func parsePoolInstanceTypes() (map[string]string, error) {
	val, ok := os.LookupEnv("RUNLET_POOL_INSTANCE_TYPES")
	trimmed := strings.TrimSpace(val)
	if !ok || trimmed == "" {
		return map[string]string{}, nil
	}
	return parseKeyValueMap("RUNLET_POOL_INSTANCE_TYPES", "pool=instanceType", trimmed)
}

func parseKeyValueMap(name, usage, raw string) (map[string]string, error) {
	pairs := strings.Split(raw, ",")
	result := make(map[string]string, len(pairs))
	seenLower := make(map[string]struct{}, len(pairs))
	for _, pair := range pairs {
		key, val, ok := strings.Cut(pair, "=")
		if !ok {
			return nil, fmt.Errorf("%s entry %q must be %s", name, strings.TrimSpace(pair), usage)
		}
		cleanKey := strings.TrimSpace(key)
		cleanVal := strings.TrimSpace(val)
		if cleanKey == "" || cleanVal == "" {
			return nil, fmt.Errorf("%s contains an empty key or value", name)
		}
		lowerKey := strings.ToLower(cleanKey)
		if _, exists := seenLower[lowerKey]; exists {
			return nil, fmt.Errorf("%s contains duplicate key %q", name, cleanKey)
		}
		seenLower[lowerKey] = struct{}{}
		result[cleanKey] = cleanVal
	}
	return result, nil
}

func parseJITPrefix(raw string) (string, error) {
	if !strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("RUNLET_JIT_PARAM_PREFIX must start with '/', got %q", raw)
	}
	if strings.HasSuffix(raw, "/") {
		return "", fmt.Errorf("RUNLET_JIT_PARAM_PREFIX must not end with '/', got %q", raw)
	}
	return raw, nil
}

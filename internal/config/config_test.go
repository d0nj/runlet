package config

import (
	"reflect"
	"testing"
	"time"
)

func setValidProvisionerEnv(t *testing.T) {
	t.Helper()
	t.Setenv("RUNLET_GITHUB_APP_ID", "123456")
	t.Setenv("RUNLET_GITHUB_PRIVATE_KEY_PARAM", "/runlet/github/app-key")
	t.Setenv("RUNLET_RUNNER_ROLE_UNIQUE_ID", "AROAEXAMPLE123456")
	t.Setenv("RUNLET_POOL_TEMPLATES", "runlet-arm64=lt-0123456789abcdef0")
	t.Setenv("RUNLET_SUBNET_IDS", "subnet-11111111, subnet-22222222")
	t.Setenv("RUNLET_QUEUE_URL", "https://sqs.us-east-1.amazonaws.com/123456789012/runlet.fifo")
}

func TestLoadWebhook(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		t.Setenv("RUNLET_WEBHOOK_SECRET_PARAM", "/runlet/github/webhook-secret")
		t.Setenv("RUNLET_QUEUE_URL", "https://sqs.us-east-1.amazonaws.com/123456789012/runlet.fifo")

		cfg, err := LoadWebhook()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.WebhookSecretParam != "/runlet/github/webhook-secret" {
			t.Fatalf("unexpected secret param: %q", cfg.WebhookSecretParam)
		}
		if cfg.QueueURL != "https://sqs.us-east-1.amazonaws.com/123456789012/runlet.fifo" {
			t.Fatalf("unexpected queue URL: %q", cfg.QueueURL)
		}
		wantLabels := []string{"runlet-ubuntu-24.04", "runlet-ubuntu-24.04-arm64"}
		if !reflect.DeepEqual(cfg.PoolLabels, wantLabels) {
			t.Fatalf("got labels %v, want %v", cfg.PoolLabels, wantLabels)
		}
	})

	t.Run("custom pool labels", func(t *testing.T) {
		t.Setenv("RUNLET_WEBHOOK_SECRET_PARAM", "/runlet/secret")
		t.Setenv("RUNLET_QUEUE_URL", "https://sqs.example/q.fifo")
		t.Setenv("RUNLET_POOL_LABELS", " runlet-arm64 , Runlet-Large ")

		cfg, err := LoadWebhook()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		wantLabels := []string{"runlet-arm64", "Runlet-Large"}
		if !reflect.DeepEqual(cfg.PoolLabels, wantLabels) {
			t.Fatalf("got labels %v, want %v", cfg.PoolLabels, wantLabels)
		}
	})

	cases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "missing secret param",
			env: map[string]string{
				"RUNLET_QUEUE_URL": "https://sqs.example/q.fifo",
			},
		},
		{
			name: "empty queue url",
			env: map[string]string{
				"RUNLET_WEBHOOK_SECRET_PARAM": "/runlet/secret",
				"RUNLET_QUEUE_URL":            "   ",
			},
		},
		{
			name: "empty label entry",
			env: map[string]string{
				"RUNLET_WEBHOOK_SECRET_PARAM": "/runlet/secret",
				"RUNLET_QUEUE_URL":            "https://sqs.example/q.fifo",
				"RUNLET_POOL_LABELS":          "runlet-arm64, ",
			},
		},
		{
			name: "duplicate case-insensitive labels",
			env: map[string]string{
				"RUNLET_WEBHOOK_SECRET_PARAM": "/runlet/secret",
				"RUNLET_QUEUE_URL":            "https://sqs.example/q.fifo",
				"RUNLET_POOL_LABELS":          "runlet-arm64,RUNLET-ARM64",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if _, err := LoadWebhook(); err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

func TestLoadProvisioner(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		setValidProvisionerEnv(t)

		cfg, err := LoadProvisioner()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.GitHubAppID != 123456 {
			t.Fatalf("got app ID %d, want 123456", cfg.GitHubAppID)
		}
		if cfg.GitHubAPIBaseURL != "https://api.github.com" {
			t.Fatalf("got base URL %q", cfg.GitHubAPIBaseURL)
		}
		if cfg.RunnerScope != "repo" {
			t.Fatalf("got scope %q, want repo", cfg.RunnerScope)
		}
		if cfg.RunnerGroupID != 1 {
			t.Fatalf("got group ID %d, want 1", cfg.RunnerGroupID)
		}
		if cfg.MaxConcurrentRunners != 5 {
			t.Fatalf("got max runners %d, want 5", cfg.MaxConcurrentRunners)
		}
		if cfg.RunnerTTL != 60*time.Minute {
			t.Fatalf("got runner TTL %v, want 60m", cfg.RunnerTTL)
		}
		if cfg.JITParamPrefix != "/runlet/jit" {
			t.Fatalf("got JIT prefix %q", cfg.JITParamPrefix)
		}
		if cfg.CapacityBackoff != 30*time.Second {
			t.Fatalf("got backoff %v, want 30s", cfg.CapacityBackoff)
		}
		if cfg.EnableSpot {
			t.Fatal("expected EnableSpot false by default")
		}
		if cfg.StandardCPUCredits {
			t.Fatal("expected StandardCPUCredits false by default")
		}
		wantSubnets := []string{"subnet-11111111", "subnet-22222222"}
		if !reflect.DeepEqual(cfg.SubnetIDs, wantSubnets) {
			t.Fatalf("got subnets %v, want %v", cfg.SubnetIDs, wantSubnets)
		}
		wantTemplates := map[string]string{"runlet-arm64": "lt-0123456789abcdef0"}
		if !reflect.DeepEqual(cfg.PoolTemplates, wantTemplates) {
			t.Fatalf("got templates %v, want %v", cfg.PoolTemplates, wantTemplates)
		}
		if len(cfg.PoolInstanceTypes) != 0 {
			t.Fatalf("expected empty PoolInstanceTypes by default, got %v", cfg.PoolInstanceTypes)
		}
		if len(cfg.AllowedInstanceTypes) != 0 {
			t.Fatalf("expected empty AllowedInstanceTypes by default, got %v", cfg.AllowedInstanceTypes)
		}
	})

	t.Run("explicit overrides", func(t *testing.T) {
		setValidProvisionerEnv(t)
		t.Setenv("RUNLET_GITHUB_API_BASE_URL", "https://github.example.com/api/v3/")
		t.Setenv("RUNLET_RUNNER_SCOPE", "org")
		t.Setenv("RUNLET_RUNNER_GROUP_ID", "42")
		t.Setenv("RUNLET_POOL_TEMPLATES", "runlet-arm64=lt-111, runlet-large=lt-222")
		t.Setenv("RUNLET_POOL_INSTANCE_TYPES", "runlet-arm64=t4g.medium, runlet-large=c7g.xlarge")
		t.Setenv("RUNLET_ALLOWED_INSTANCE_TYPES", "t4g.medium, c7g.xlarge , m7g.large")
		t.Setenv("RUNLET_MAX_CONCURRENT_RUNNERS", "10")
		t.Setenv("RUNLET_RUNNER_TTL_MINUTES", "120")
		t.Setenv("RUNLET_JIT_PARAM_PREFIX", "/custom/jit")
		t.Setenv("RUNLET_KMS_KEY_ID", "arn:aws:kms:us-east-1:123456789012:key/abc")
		t.Setenv("RUNLET_CAPACITY_BACKOFF_SECONDS", "45")
		t.Setenv("RUNLET_ENABLE_SPOT", "true")
		t.Setenv("RUNLET_T_STANDARD_CREDITS", "true")

		cfg, err := LoadProvisioner()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.GitHubAPIBaseURL != "https://github.example.com/api/v3" {
			t.Fatalf("got base URL %q", cfg.GitHubAPIBaseURL)
		}
		if cfg.RunnerScope != "org" || cfg.RunnerGroupID != 42 {
			t.Fatalf("got scope=%q group=%d", cfg.RunnerScope, cfg.RunnerGroupID)
		}
		if cfg.MaxConcurrentRunners != 10 || cfg.RunnerTTL != 120*time.Minute {
			t.Fatalf("got max=%d ttl=%v", cfg.MaxConcurrentRunners, cfg.RunnerTTL)
		}
		if cfg.JITParamPrefix != "/custom/jit" || cfg.KMSKeyID != "arn:aws:kms:us-east-1:123456789012:key/abc" {
			t.Fatalf("got prefix=%q kms=%q", cfg.JITParamPrefix, cfg.KMSKeyID)
		}
		if cfg.CapacityBackoff != 45*time.Second || !cfg.EnableSpot || !cfg.StandardCPUCredits {
			t.Fatalf("got backoff=%v spot=%v standard_cpu_credits=%v", cfg.CapacityBackoff, cfg.EnableSpot, cfg.StandardCPUCredits)
		}
		wantTemplates := map[string]string{
			"runlet-arm64": "lt-111",
			"runlet-large": "lt-222",
		}
		if !reflect.DeepEqual(cfg.PoolTemplates, wantTemplates) {
			t.Fatalf("got templates %v, want %v", cfg.PoolTemplates, wantTemplates)
		}
		wantInstanceTypes := map[string]string{
			"runlet-arm64": "t4g.medium",
			"runlet-large": "c7g.xlarge",
		}
		if !reflect.DeepEqual(cfg.PoolInstanceTypes, wantInstanceTypes) {
			t.Fatalf("got instance types %v, want %v", cfg.PoolInstanceTypes, wantInstanceTypes)
		}
		wantAllowed := []string{"t4g.medium", "c7g.xlarge", "m7g.large"}
		if !reflect.DeepEqual(cfg.AllowedInstanceTypes, wantAllowed) {
			t.Fatalf("got allowed instance types %v, want %v", cfg.AllowedInstanceTypes, wantAllowed)
		}
	})

	t.Run("whitespace optional instance fields treated as empty", func(t *testing.T) {
		setValidProvisionerEnv(t)
		t.Setenv("RUNLET_POOL_INSTANCE_TYPES", "   ")
		t.Setenv("RUNLET_ALLOWED_INSTANCE_TYPES", "   ")

		cfg, err := LoadProvisioner()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.PoolInstanceTypes == nil || len(cfg.PoolInstanceTypes) != 0 {
			t.Fatalf("expected empty non-nil PoolInstanceTypes, got %#v", cfg.PoolInstanceTypes)
		}
		if cfg.AllowedInstanceTypes != nil {
			t.Fatalf("expected nil AllowedInstanceTypes, got %#v", cfg.AllowedInstanceTypes)
		}
	})

	invalidCases := []struct {
		name string
		key  string
		val  string
	}{
		{"zero app id", "RUNLET_GITHUB_APP_ID", "0"},
		{"non-numeric app id", "RUNLET_GITHUB_APP_ID", "abc"},
		{"missing private key param", "RUNLET_GITHUB_PRIVATE_KEY_PARAM", ""},
		{"invalid runner scope", "RUNLET_RUNNER_SCOPE", "enterprise"},
		{"zero runner group id", "RUNLET_RUNNER_GROUP_ID", "0"},
		{"missing role unique id", "RUNLET_RUNNER_ROLE_UNIQUE_ID", " "},
		{"malformed pool template", "RUNLET_POOL_TEMPLATES", "runlet-arm64"},
		{"empty pool template value", "RUNLET_POOL_TEMPLATES", "runlet-arm64="},
		{"duplicate pool template", "RUNLET_POOL_TEMPLATES", "runlet-arm64=lt-1,RUNLET-ARM64=lt-2"},
		{"malformed pool instance type", "RUNLET_POOL_INSTANCE_TYPES", "runlet-arm64"},
		{"empty pool instance type key", "RUNLET_POOL_INSTANCE_TYPES", "=t4g.medium"},
		{"empty pool instance type value", "RUNLET_POOL_INSTANCE_TYPES", "runlet-arm64="},
		{"trailing comma in pool instance types", "RUNLET_POOL_INSTANCE_TYPES", "runlet-arm64=t4g.medium,"},
		{"duplicate pool instance type", "RUNLET_POOL_INSTANCE_TYPES", "runlet-arm64=t4g.medium,RUNLET-ARM64=c7g.large"},
		{"empty allowed instance type entry", "RUNLET_ALLOWED_INSTANCE_TYPES", "t4g.medium, "},
		{"empty subnet entry", "RUNLET_SUBNET_IDS", "subnet-1, "},
		{"zero max runners", "RUNLET_MAX_CONCURRENT_RUNNERS", "0"},
		{"ttl too low", "RUNLET_RUNNER_TTL_MINUTES", "4"},
		{"ttl too high", "RUNLET_RUNNER_TTL_MINUTES", "361"},
		{"jit prefix missing leading slash", "RUNLET_JIT_PARAM_PREFIX", "runlet/jit"},
		{"jit prefix trailing slash", "RUNLET_JIT_PARAM_PREFIX", "/runlet/jit/"},
		{"backoff too low", "RUNLET_CAPACITY_BACKOFF_SECONDS", "4"},
		{"invalid bool", "RUNLET_ENABLE_SPOT", "notabool"},
		{"invalid standard cpu credits bool", "RUNLET_T_STANDARD_CREDITS", "notabool"},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			setValidProvisionerEnv(t)
			t.Setenv(tc.key, tc.val)
			if _, err := LoadProvisioner(); err == nil {
				t.Fatalf("expected error for %s=%q, got nil", tc.key, tc.val)
			}
		})
	}
}

func TestLoadReaper(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		cfg, err := LoadReaper()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.HardTTL != 75*time.Minute {
			t.Fatalf("got hard TTL %v, want 75m", cfg.HardTTL)
		}
		if cfg.JITParamPrefix != "/runlet/jit" {
			t.Fatalf("got prefix %q", cfg.JITParamPrefix)
		}
		if cfg.JITParamMaxAge != 10*time.Minute {
			t.Fatalf("got max age %v, want 10m", cfg.JITParamMaxAge)
		}
	})

	t.Run("overrides", func(t *testing.T) {
		t.Setenv("RUNLET_HARD_TTL_MINUTES", "90")
		t.Setenv("RUNLET_JIT_PARAM_PREFIX", "/ci/jit")
		t.Setenv("RUNLET_JIT_PARAM_MAX_AGE_MINUTES", "15")

		cfg, err := LoadReaper()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.HardTTL != 90*time.Minute || cfg.JITParamPrefix != "/ci/jit" || cfg.JITParamMaxAge != 15*time.Minute {
			t.Fatalf("unexpected reaper config: %+v", cfg)
		}
	})

	invalidCases := []struct {
		name string
		key  string
		val  string
	}{
		{"hard ttl too low", "RUNLET_HARD_TTL_MINUTES", "4"},
		{"hard ttl non-numeric", "RUNLET_HARD_TTL_MINUTES", "abc"},
		{"jit prefix no leading slash", "RUNLET_JIT_PARAM_PREFIX", "jit"},
		{"jit prefix trailing slash", "RUNLET_JIT_PARAM_PREFIX", "/runlet/jit/"},
		{"jit max age too low", "RUNLET_JIT_PARAM_MAX_AGE_MINUTES", "0"},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.key, tc.val)
			if _, err := LoadReaper(); err == nil {
				t.Fatalf("expected error for %s=%q, got nil", tc.key, tc.val)
			}
		})
	}
}

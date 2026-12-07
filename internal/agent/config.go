package agent

import (
	"strconv"
	"strings"
)

const (
	defaultRunnerTTLMinutes = 60
	defaultJITParamPrefix   = "/runlet/jit"
)

type UserDataConfig struct {
	RunnerTTLMinutes int
	JITParamPrefix   string
	RunnerLogGroup   string
}

func ParseUserDataConfig(raw string) UserDataConfig {
	cfg := UserDataConfig{
		RunnerTTLMinutes: defaultRunnerTTLMinutes,
		JITParamPrefix:   defaultJITParamPrefix,
		RunnerLogGroup:   "",
	}

	lines := strings.Split(raw, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		trimmed = strings.TrimPrefix(trimmed, "export ")
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = unquoteConfigValue(strings.TrimSpace(val))

		switch key {
		case "RUNNER_TTL_MINUTES":
			parsed, err := strconv.Atoi(val)
			if err == nil && parsed > 0 {
				cfg.RunnerTTLMinutes = parsed
			}
		case "JIT_PARAM_PREFIX":
			cleaned := strings.TrimRight(val, "/")
			if cleaned != "" {
				cfg.JITParamPrefix = cleaned
			}
		case "RUNNER_LOG_GROUP":
			cfg.RunnerLogGroup = val
		}
	}

	return cfg
}

func unquoteConfigValue(val string) string {
	if len(val) >= 2 {
		if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
			return val[1 : len(val)-1]
		}
	}
	return val
}

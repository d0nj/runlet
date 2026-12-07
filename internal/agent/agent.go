package agent

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	defaultPollInterval      = 500 * time.Millisecond
	defaultPollTimeout       = 30 * time.Second
	defaultDeleteWaitTimeout = 3 * time.Second
	defaultLogFile           = "/var/log/runlet-bootstrap.log"
)

type MetadataFetcher interface {
	FetchMetadata(ctx context.Context) (Metadata, error)
}

type SSMClient interface {
	GetParameter(ctx context.Context, name string) (string, error)
	DeleteParameter(ctx context.Context, name string) error
}

type CommandRunner interface {
	ArmTTL(ttlMinutes int) error
	GrowRootFS() error
	RunRunner(ctx context.Context, jitConfig string, stdout, stderr io.Writer) error
	FlushLogs(region, logGroup, instanceID, logFile string) error
	Poweroff() error
	LogBootTiming(w io.Writer)
}

type Agent struct {
	Metadata          MetadataFetcher
	Runner            CommandRunner
	NewSSM            func(ctx context.Context, region string) (SSMClient, error)
	PollInterval      time.Duration
	PollTimeout       time.Duration
	DeleteWaitTimeout time.Duration
	LogFile           string
	Output            io.Writer
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func newSyncWriter(w io.Writer) *syncWriter {
	if w == nil {
		w = io.Discard
	}
	return &syncWriter{w: w}
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func (a *Agent) Run(ctx context.Context) error {
	start := time.Now()
	pollInterval := a.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}
	pollTimeout := a.PollTimeout
	if pollTimeout <= 0 {
		pollTimeout = defaultPollTimeout
	}
	deleteWaitTimeout := a.DeleteWaitTimeout
	if deleteWaitTimeout <= 0 {
		deleteWaitTimeout = defaultDeleteWaitTimeout
	}
	logFile := a.LogFile
	if logFile == "" {
		logFile = defaultLogFile
	}
	out := newSyncWriter(a.Output)

	var meta Metadata
	var cfg UserDataConfig
	var deleteWG sync.WaitGroup
	var bgWG sync.WaitGroup

	defer func() {
		waitGroupTimeout(&deleteWG, deleteWaitTimeout)
		waitGroupTimeout(&bgWG, deleteWaitTimeout)
		if a.Runner != nil {
			a.Runner.LogBootTiming(out)
			if err := a.Runner.FlushLogs(meta.Region, cfg.RunnerLogGroup, meta.InstanceID, logFile); err != nil {
				logLine(out, "flush logs failed: %v", err)
			}
			if err := a.Runner.Poweroff(); err != nil {
				logLine(out, "poweroff failed: %v", err)
			}
		}
	}()

	if a.Metadata == nil {
		return fmt.Errorf("metadata fetcher is required")
	}
	if a.Runner == nil {
		return fmt.Errorf("command runner is required")
	}
	if a.NewSSM == nil {
		return fmt.Errorf("ssm client factory is required")
	}

	logLine(out, "runlet-agent starting at %s (uptime=%s)", start.UTC().Format(time.RFC3339Nano), readProcUptime())

	var err error
	metaStart := time.Now()
	meta, err = a.Metadata.FetchMetadata(ctx)
	if err != nil {
		logLine(out, "metadata fetch failed after %s: %v", time.Since(metaStart).Round(time.Millisecond), err)
		return fmt.Errorf("fetch metadata: %w", err)
	}

	cfg = ParseUserDataConfig(meta.UserData)
	logLine(
		out,
		"metadata ready in %s (instance=%s region=%s ttl=%dm prefix=%s log_group=%s)",
		time.Since(metaStart).Round(time.Millisecond),
		meta.InstanceID,
		meta.Region,
		cfg.RunnerTTLMinutes,
		cfg.JITParamPrefix,
		cfg.RunnerLogGroup,
	)

	bgWG.Add(2)
	go func() {
		defer bgWG.Done()
		if armErr := a.Runner.ArmTTL(cfg.RunnerTTLMinutes); armErr != nil {
			logLine(out, "arm ttl failed: %v", armErr)
		}
	}()
	go func() {
		defer bgWG.Done()
		if growErr := a.Runner.GrowRootFS(); growErr != nil {
			logLine(out, "grow rootfs failed: %v", growErr)
		}
	}()

	ssmClient, err := a.NewSSM(ctx, meta.Region)
	if err != nil {
		logLine(out, "ssm client init failed: %v", err)
		return fmt.Errorf("init ssm client: %w", err)
	}

	paramName := strings.TrimRight(cfg.JITParamPrefix, "/") + "/" + meta.InstanceID
	pollStart := time.Now()
	jitPayload, err := pollJITParameter(ctx, ssmClient, paramName, pollInterval, pollTimeout)
	if err != nil {
		logLine(out, "poll ssm parameter %s failed after %s: %v", paramName, time.Since(pollStart).Round(time.Millisecond), err)
		return err
	}

	deleteWG.Add(1)
	go func() {
		defer deleteWG.Done()
		delCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteWaitTimeout)
		defer cancel()
		if delErr := ssmClient.DeleteParameter(delCtx, paramName); delErr != nil {
			logLine(out, "delete ssm parameter %s failed: %v", paramName, delErr)
		}
	}()

	logLine(
		out,
		"fetched jit parameter %s in %s (boot_elapsed=%s), starting runner",
		paramName,
		time.Since(pollStart).Round(time.Millisecond),
		time.Since(start).Round(time.Millisecond),
	)

	if err := a.Runner.RunRunner(ctx, jitPayload, out, out); err != nil {
		logLine(out, "runner exited with error after %s: %v", time.Since(start).Round(time.Millisecond), err)
		return fmt.Errorf("run runner: %w", err)
	}

	logLine(out, "runner completed successfully (total_elapsed=%s)", time.Since(start).Round(time.Millisecond))
	return nil
}

func pollJITParameter(ctx context.Context, client SSMClient, paramName string, interval, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error

	for {
		val, err := client.GetParameter(ctx, paramName)
		if err == nil && strings.TrimSpace(val) != "" {
			return val, nil
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("ssm parameter %s is empty", paramName)
		}

		if ctx.Err() != nil {
			return "", fmt.Errorf("poll ssm parameter %s cancelled: %w", paramName, ctx.Err())
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		wait := interval
		if remaining < wait {
			wait = remaining
		}
		if sleepErr := sleepWithContext(ctx, wait); sleepErr != nil {
			return "", fmt.Errorf("poll ssm parameter %s interrupted: %w", paramName, sleepErr)
		}
	}

	return "", fmt.Errorf("timed out waiting for ssm parameter %s after %s: %w", paramName, timeout, lastErr)
}

func waitGroupTimeout(wg *sync.WaitGroup, timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func logLine(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, "[runlet-agent] "+format+"\n", args...)
}

func readProcUptime() string {
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return "n/a"
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return "n/a"
	}
	return fields[0] + "s"
}

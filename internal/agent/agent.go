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
	defaultLogFlushTimeout   = 4 * time.Second
	maxTailLogLines          = 200
	defaultLogFile           = "/var/log/runlet-bootstrap.log"
)

type MetadataFetcher interface {
	FetchMetadata(ctx context.Context) (Metadata, error)
}

type SSMClient interface {
	GetParameter(ctx context.Context, name string) (string, error)
	DeleteParameter(ctx context.Context, name string) error
}

type LogFlusher interface {
	PutLog(ctx context.Context, logGroup, streamName, message string) error
}

type CommandRunner interface {
	ArmTTL(ttlMinutes int) error
	GrowRootFS() error
	PrepareRunnerFS() error
	RunRunner(ctx context.Context, jitConfig string, stdout, stderr io.Writer) error
	Poweroff() error
	LogBootTiming(w io.Writer)
}

type Agent struct {
	Metadata          MetadataFetcher
	Runner            CommandRunner
	NewSSM            func(ctx context.Context, region string) (SSMClient, error)
	NewLogs           func(ctx context.Context, region string) (LogFlusher, error)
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
	var logsClient LogFlusher
	var prepWG sync.WaitGroup
	var deleteWG sync.WaitGroup
	var bgWG sync.WaitGroup
	var flushWG sync.WaitGroup

	defer func() {
		waitGroupTimeout(&prepWG, deleteWaitTimeout)
		waitGroupTimeout(&deleteWG, deleteWaitTimeout)
		waitGroupTimeout(&bgWG, deleteWaitTimeout)
		waitGroupTimeout(&flushWG, deleteWaitTimeout)
		if a.Runner != nil {
			a.Runner.LogBootTiming(out)
			if logsClient == nil && a.NewLogs != nil && meta.Region != "" {
				initCtx, cancel := context.WithTimeout(context.Background(), defaultLogFlushTimeout)
				lc, lcErr := a.NewLogs(initCtx, meta.Region)
				cancel()
				if lcErr != nil {
					logLine(out, "logs client init failed: %v", lcErr)
				} else {
					logsClient = lc
				}
			}
			flushLogSnapshot(meta.Region, cfg.RunnerLogGroup, meta.InstanceID, logFile, logsClient, out)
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

	var prepErr error
	var prepElapsed time.Duration
	prepWG.Add(1)
	go func() {
		defer prepWG.Done()
		prepStart := time.Now()
		prepErr = a.Runner.PrepareRunnerFS()
		prepElapsed = time.Since(prepStart).Round(time.Millisecond)
	}()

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

	if a.NewLogs != nil && meta.Region != "" {
		lc, lcErr := a.NewLogs(ctx, meta.Region)
		if lcErr != nil {
			logLine(out, "logs client init failed: %v", lcErr)
		} else {
			logsClient = lc
		}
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

	prepWG.Wait()
	if prepErr != nil {
		logLine(out, "prepare runner fs failed after %s: %v", prepElapsed, prepErr)
		return prepErr
	}
	logLine(out, "runner fs ready in %s", prepElapsed)

	logLine(
		out,
		"fetched jit parameter %s in %s (boot_elapsed=%s), starting runner",
		paramName,
		time.Since(pollStart).Round(time.Millisecond),
		time.Since(start).Round(time.Millisecond),
	)

	a.Runner.LogBootTiming(out)
	flushWG.Add(1)
	go func(region, logGroup, instanceID, path string, client LogFlusher) {
		defer flushWG.Done()
		flushLogSnapshot(region, logGroup, instanceID, path, client, out)
	}(meta.Region, cfg.RunnerLogGroup, meta.InstanceID, logFile, logsClient)

	if err := a.Runner.RunRunner(ctx, jitPayload, out, out); err != nil {
		logLine(out, "runner exited with error after %s: %v", time.Since(start).Round(time.Millisecond), err)
		return fmt.Errorf("run runner: %w", err)
	}

	logLine(out, "runner completed successfully (total_elapsed=%s)", time.Since(start).Round(time.Millisecond))
	return nil
}

func flushLogSnapshot(region, logGroup, instanceID, logFile string, logsClient LogFlusher, out io.Writer) {
	if logsClient == nil || region == "" || logGroup == "" || instanceID == "" || logFile == "" {
		return
	}
	raw, err := os.ReadFile(logFile)
	if err != nil || len(raw) == 0 {
		return
	}
	tailText := tailLines(string(raw), maxTailLogLines)
	if strings.TrimSpace(tailText) == "" {
		return
	}
	flushCtx, cancel := context.WithTimeout(context.Background(), defaultLogFlushTimeout)
	defer cancel()
	if err := logsClient.PutLog(flushCtx, logGroup, instanceID, tailText); err != nil {
		logLine(out, "flush logs failed: %v", err)
	}
}

func tailLines(content string, maxLines int) string {
	lines := strings.Split(content, "\n")
	if len(lines) <= maxLines {
		return content
	}
	return strings.Join(lines[len(lines)-maxLines:], "\n")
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

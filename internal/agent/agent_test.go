package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseUserDataConfig(t *testing.T) {
	t.Run("defaults on empty input", func(t *testing.T) {
		cfg := ParseUserDataConfig("")
		if cfg.RunnerTTLMinutes != 60 {
			t.Fatalf("got RunnerTTLMinutes=%d, want 60", cfg.RunnerTTLMinutes)
		}
		if cfg.JITParamPrefix != "/runlet/jit" {
			t.Fatalf("got JITParamPrefix=%q, want /runlet/jit", cfg.JITParamPrefix)
		}
		if cfg.RunnerLogGroup != "" {
			t.Fatalf("got RunnerLogGroup=%q, want empty", cfg.RunnerLogGroup)
		}
	})

	t.Run("rendered bootstrap snippet with CRLF and quotes", func(t *testing.T) {
		raw := strings.Join([]string{
			"#!/usr/bin/env bash",
			"set -euo pipefail",
			`RUNNER_TTL_MINUTES="45"`,
			`JIT_PARAM_PREFIX='/custom/jit/'`,
			`RUNNER_LOG_GROUP="/aws/runlet/runners"`,
			"RUNNER_VERSION=2.323.0",
		}, "\r\n")

		cfg := ParseUserDataConfig(raw)
		if cfg.RunnerTTLMinutes != 45 {
			t.Fatalf("got RunnerTTLMinutes=%d, want 45", cfg.RunnerTTLMinutes)
		}
		if cfg.JITParamPrefix != "/custom/jit" {
			t.Fatalf("got JITParamPrefix=%q, want /custom/jit", cfg.JITParamPrefix)
		}
		if cfg.RunnerLogGroup != "/aws/runlet/runners" {
			t.Fatalf("got RunnerLogGroup=%q, want /aws/runlet/runners", cfg.RunnerLogGroup)
		}
	})

	t.Run("unquoted and invalid ttl keeps default", func(t *testing.T) {
		raw := "RUNNER_TTL_MINUTES=not-a-number\nJIT_PARAM_PREFIX=/org/jit\nRUNNER_LOG_GROUP=my-group\n"
		cfg := ParseUserDataConfig(raw)
		if cfg.RunnerTTLMinutes != 60 {
			t.Fatalf("got RunnerTTLMinutes=%d, want 60", cfg.RunnerTTLMinutes)
		}
		if cfg.JITParamPrefix != "/org/jit" {
			t.Fatalf("got JITParamPrefix=%q, want /org/jit", cfg.JITParamPrefix)
		}
		if cfg.RunnerLogGroup != "my-group" {
			t.Fatalf("got RunnerLogGroup=%q, want my-group", cfg.RunnerLogGroup)
		}
	})
}

func TestIMDSClientFetchMetadata(t *testing.T) {
	t.Run("IMDSv2 flow with transient retries", func(t *testing.T) {
		var tokenAttempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/latest/api/token":
				if r.Method != http.MethodPut {
					t.Errorf("token method=%s, want PUT", r.Method)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				if r.Header.Get("X-aws-ec2-metadata-token-ttl-seconds") != "60" {
					t.Errorf("unexpected ttl header: %q", r.Header.Get("X-aws-ec2-metadata-token-ttl-seconds"))
				}
				if tokenAttempts.Add(1) <= 2 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = io.WriteString(w, "tok-123")
			case "/latest/meta-data/instance-id":
				if r.Header.Get("X-aws-ec2-metadata-token") != "tok-123" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = io.WriteString(w, "i-0abc123\n")
			case "/latest/meta-data/placement/region":
				if r.Header.Get("X-aws-ec2-metadata-token") != "tok-123" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = io.WriteString(w, "us-west-2")
			case "/latest/user-data":
				if r.Header.Get("X-aws-ec2-metadata-token") != "tok-123" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = io.WriteString(w, "RUNNER_TTL_MINUTES=30\n")
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		client := &IMDSClient{
			BaseURL:       srv.URL,
			HTTPClient:    srv.Client(),
			RetryInterval: 5 * time.Millisecond,
			RetryTimeout:  time.Second,
		}

		meta, err := client.FetchMetadata(context.Background())
		if err != nil {
			t.Fatalf("FetchMetadata failed: %v", err)
		}
		if tokenAttempts.Load() != 3 {
			t.Fatalf("got %d token attempts, want 3", tokenAttempts.Load())
		}
		if meta.InstanceID != "i-0abc123" {
			t.Fatalf("got InstanceID=%q, want i-0abc123", meta.InstanceID)
		}
		if meta.Region != "us-west-2" {
			t.Fatalf("got Region=%q, want us-west-2", meta.Region)
		}
		if meta.UserData != "RUNNER_TTL_MINUTES=30\n" {
			t.Fatalf("got UserData=%q", meta.UserData)
		}
	})

	t.Run("missing instance id returns error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/latest/api/token":
				_, _ = io.WriteString(w, "tok-123")
			case "/latest/meta-data/instance-id":
				_, _ = io.WriteString(w, "   ")
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		client := &IMDSClient{
			BaseURL:       srv.URL,
			HTTPClient:    srv.Client(),
			RetryInterval: 5 * time.Millisecond,
			RetryTimeout:  50 * time.Millisecond,
		}

		_, err := client.FetchMetadata(context.Background())
		if err == nil {
			t.Fatalf("expected error for empty instance-id, got nil")
		}
	})
}

type fakeMetadata struct {
	meta Metadata
	err  error
}

func (f *fakeMetadata) FetchMetadata(ctx context.Context) (Metadata, error) {
	return f.meta, f.err
}

type fakeSSM struct {
	mu      sync.Mutex
	results []ssmResult
	idx     int
	deleted []string
	delErr  error
	delWait time.Duration
	events  *eventLog
}

type ssmResult struct {
	val string
	err error
}

func (f *fakeSSM) GetParameter(ctx context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.idx >= len(f.results) {
		return "", errors.New("ParameterNotFound")
	}
	res := f.results[f.idx]
	f.idx++
	return res.val, res.err
}

func (f *fakeSSM) DeleteParameter(ctx context.Context, name string) error {
	if f.delWait > 0 {
		time.Sleep(f.delWait)
	}
	f.mu.Lock()
	f.deleted = append(f.deleted, name)
	f.mu.Unlock()
	if f.events != nil {
		f.events.add("delete:" + name)
	}
	return f.delErr
}

type eventLog struct {
	mu    sync.Mutex
	items []string
}

func (e *eventLog) add(item string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.items = append(e.items, item)
}

func (e *eventLog) snapshot() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, len(e.items))
	copy(out, e.items)
	return out
}

type logCall struct {
	logGroup   string
	streamName string
	message    string
}

type fakeLogFlusher struct {
	mu     sync.Mutex
	calls  []logCall
	err    error
	events *eventLog
}

func (f *fakeLogFlusher) PutLog(ctx context.Context, logGroup, streamName, message string) error {
	f.mu.Lock()
	f.calls = append(f.calls, logCall{
		logGroup:   logGroup,
		streamName: streamName,
		message:    message,
	})
	f.mu.Unlock()
	if f.events != nil {
		f.events.add("put-log")
	}
	return f.err
}

func (f *fakeLogFlusher) snapshot() []logCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]logCall, len(f.calls))
	copy(out, f.calls)
	return out
}

type fakeRunner struct {
	mu              sync.Mutex
	ttlArmed        int
	growCalled      bool
	prepCalled      bool
	prepErr         error
	prepWait        time.Duration
	jitReceived     string
	runErr          error
	poweroffCalled  bool
	bootTimingCalls int
	events          *eventLog
}

func (r *fakeRunner) ArmTTL(ttlMinutes int) error {
	r.mu.Lock()
	r.ttlArmed = ttlMinutes
	r.mu.Unlock()
	if r.events != nil {
		r.events.add("arm-ttl")
	}
	return nil
}

func (r *fakeRunner) GrowRootFS() error {
	r.mu.Lock()
	r.growCalled = true
	r.mu.Unlock()
	if r.events != nil {
		r.events.add("grow-rootfs")
	}
	return nil
}

func (r *fakeRunner) PrepareRunnerFS() error {
	if r.prepWait > 0 {
		time.Sleep(r.prepWait)
	}
	r.mu.Lock()
	r.prepCalled = true
	r.mu.Unlock()
	if r.events != nil {
		r.events.add("prepare-runner-fs")
	}
	return r.prepErr
}

func (r *fakeRunner) RunRunner(ctx context.Context, jitConfig string, stdout, stderr io.Writer) error {
	r.mu.Lock()
	r.jitReceived = jitConfig
	r.mu.Unlock()
	if r.events != nil {
		r.events.add("run-runner")
	}
	_, _ = io.WriteString(stdout, "runner job finished\n")
	return r.runErr
}

func (r *fakeRunner) Poweroff() error {
	r.mu.Lock()
	r.poweroffCalled = true
	r.mu.Unlock()
	if r.events != nil {
		r.events.add("poweroff")
	}
	return nil
}

func (r *fakeRunner) LogBootTiming(w io.Writer) {
	r.mu.Lock()
	r.bootTimingCalls++
	r.mu.Unlock()
	if r.events != nil {
		r.events.add("boot-timing")
	}
	_, _ = io.WriteString(w, "boot timing ok\n")
}

func TestAgentRunHappyPath(t *testing.T) {
	const jitSecret = "super-secret-jit-payload-do-not-log"
	events := &eventLog{}
	ssmClient := &fakeSSM{
		results: []ssmResult{
			{err: errors.New("ParameterNotFound")},
			{val: ""},
			{val: jitSecret},
		},
		delWait: 20 * time.Millisecond,
		events:  events,
	}
	logFlusher := &fakeLogFlusher{events: events}
	runner := &fakeRunner{
		prepWait: 15 * time.Millisecond,
		events:   events,
	}
	var out bytes.Buffer
	logPath := filepath.Join(t.TempDir(), "bootstrap.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("create temp log file: %v", err)
	}
	defer logFile.Close()

	ag := &Agent{
		Metadata: &fakeMetadata{
			meta: Metadata{
				InstanceID: "i-12345",
				Region:     "us-east-1",
				UserData:   "RUNNER_TTL_MINUTES=\"45\"\nJIT_PARAM_PREFIX=\"/runlet/jit\"\nRUNNER_LOG_GROUP=\"/aws/runlet/runners\"\n",
			},
		},
		Runner:            runner,
		PollInterval:      5 * time.Millisecond,
		PollTimeout:       time.Second,
		DeleteWaitTimeout: time.Second,
		LogFile:           logPath,
		Output:            io.MultiWriter(&out, logFile),
		NewSSM: func(ctx context.Context, region string) (SSMClient, error) {
			if region != "us-east-1" {
				t.Fatalf("got region=%q, want us-east-1", region)
			}
			return ssmClient, nil
		},
		NewLogs: func(ctx context.Context, region string) (LogFlusher, error) {
			if region != "us-east-1" {
				t.Fatalf("got logs region=%q, want us-east-1", region)
			}
			return logFlusher, nil
		},
	}

	if err := ag.Run(context.Background()); err != nil {
		t.Fatalf("Agent.Run returned error: %v", err)
	}

	if runner.jitReceived != jitSecret {
		t.Fatalf("got jitReceived=%q, want %q", runner.jitReceived, jitSecret)
	}
	if strings.Contains(out.String(), jitSecret) {
		t.Fatalf("jit secret leaked into output logs: %s", out.String())
	}
	if runner.ttlArmed != 45 || !runner.growCalled || !runner.prepCalled {
		t.Fatalf("expected ArmTTL(45), GrowRootFS(), and PrepareRunnerFS(), got ttl=%d grow=%v prep=%v", runner.ttlArmed, runner.growCalled, runner.prepCalled)
	}
	if !runner.poweroffCalled || runner.bootTimingCalls != 2 {
		t.Fatalf("cleanup not fully invoked: poweroff=%v timing=%d", runner.poweroffCalled, runner.bootTimingCalls)
	}

	logCalls := logFlusher.snapshot()
	if len(logCalls) != 2 {
		t.Fatalf("got %d PutLog calls, want 2 (startup and shutdown)", len(logCalls))
	}
	for i, call := range logCalls {
		if call.logGroup != "/aws/runlet/runners" || call.streamName != "i-12345" {
			t.Fatalf("PutLog call %d unexpected target: group=%q stream=%q", i, call.logGroup, call.streamName)
		}
		if !strings.Contains(call.message, "boot timing ok") {
			t.Fatalf("PutLog call %d missing boot timing line: %q", i, call.message)
		}
		if strings.Contains(call.message, jitSecret) {
			t.Fatalf("PutLog call %d leaked jit secret", i)
		}
	}

	ssmClient.mu.Lock()
	deleted := append([]string(nil), ssmClient.deleted...)
	ssmClient.mu.Unlock()
	if !slices.Equal(deleted, []string{"/runlet/jit/i-12345"}) {
		t.Fatalf("got deleted=%v, want [/runlet/jit/i-12345]", deleted)
	}

	ev := events.snapshot()
	prepIdx := slices.Index(ev, "prepare-runner-fs")
	runIdx := slices.Index(ev, "run-runner")
	delIdx := slices.Index(ev, "delete:/runlet/jit/i-12345")
	firstTimingIdx := slices.Index(ev, "boot-timing")
	lastTimingIdx := lastIndex(ev, "boot-timing")
	lastPutIdx := lastIndex(ev, "put-log")
	poweroffIdx := slices.Index(ev, "poweroff")
	if prepIdx == -1 || runIdx == -1 || delIdx == -1 || firstTimingIdx == -1 || lastTimingIdx == -1 || lastPutIdx == -1 || poweroffIdx == -1 {
		t.Fatalf("missing lifecycle events in %v", ev)
	}
	if !(prepIdx < runIdx && firstTimingIdx < runIdx) {
		t.Fatalf("expected prepare-runner-fs and startup boot-timing before run-runner in %v", ev)
	}
	if !(runIdx < lastTimingIdx && delIdx < lastTimingIdx && lastTimingIdx < lastPutIdx && lastPutIdx < poweroffIdx) {
		t.Fatalf("unexpected cleanup ordering: %v", ev)
	}
}

func lastIndex(items []string, target string) int {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i] == target {
			return i
		}
	}
	return -1
}

func TestAgentRunErrorPaths(t *testing.T) {
	t.Run("metadata failure still runs cleanup without panic", func(t *testing.T) {
		events := &eventLog{}
		runner := &fakeRunner{events: events}
		logFlusher := &fakeLogFlusher{events: events}
		var out bytes.Buffer

		ag := &Agent{
			Metadata:          &fakeMetadata{err: errors.New("imds unreachable")},
			Runner:            runner,
			PollInterval:      5 * time.Millisecond,
			PollTimeout:       50 * time.Millisecond,
			DeleteWaitTimeout: 50 * time.Millisecond,
			LogFile:           filepath.Join(t.TempDir(), "bootstrap.log"),
			Output:            &out,
			NewSSM: func(ctx context.Context, region string) (SSMClient, error) {
				t.Fatalf("NewSSM should not be called when metadata fails")
				return nil, nil
			},
			NewLogs: func(ctx context.Context, region string) (LogFlusher, error) {
				t.Fatalf("NewLogs should not be called when metadata fails")
				return logFlusher, nil
			},
		}

		err := ag.Run(context.Background())
		if err == nil {
			t.Fatalf("expected error on metadata failure, got nil")
		}
		if !runner.poweroffCalled || runner.bootTimingCalls != 1 {
			t.Fatalf("expected cleanup on metadata failure: poweroff=%v timing=%d", runner.poweroffCalled, runner.bootTimingCalls)
		}
		if len(logFlusher.snapshot()) != 0 {
			t.Fatalf("expected no PutLog calls on metadata failure")
		}
		ev := events.snapshot()
		timingIdx := slices.Index(ev, "boot-timing")
		poweroffIdx := slices.Index(ev, "poweroff")
		if timingIdx == -1 || poweroffIdx == -1 || timingIdx >= poweroffIdx {
			t.Fatalf("unexpected event order: %v", ev)
		}
	})

	t.Run("ssm poll timeout still runs cleanup", func(t *testing.T) {
		events := &eventLog{}
		runner := &fakeRunner{events: events}
		ssmClient := &fakeSSM{events: events}
		logFlusher := &fakeLogFlusher{events: events}
		var out bytes.Buffer
		logPath := filepath.Join(t.TempDir(), "bootstrap.log")
		logFile, err := os.Create(logPath)
		if err != nil {
			t.Fatalf("create temp log file: %v", err)
		}
		defer logFile.Close()

		ag := &Agent{
			Metadata: &fakeMetadata{
				meta: Metadata{
					InstanceID: "i-timeout",
					Region:     "eu-west-1",
					UserData:   "RUNNER_LOG_GROUP=/aws/runlet/timeout\n",
				},
			},
			Runner:            runner,
			PollInterval:      5 * time.Millisecond,
			PollTimeout:       25 * time.Millisecond,
			DeleteWaitTimeout: 50 * time.Millisecond,
			LogFile:           logPath,
			Output:            io.MultiWriter(&out, logFile),
			NewSSM: func(ctx context.Context, region string) (SSMClient, error) {
				return ssmClient, nil
			},
			NewLogs: func(ctx context.Context, region string) (LogFlusher, error) {
				return logFlusher, nil
			},
		}

		err = ag.Run(context.Background())
		if err == nil {
			t.Fatalf("expected ssm timeout error, got nil")
		}
		if runner.jitReceived != "" {
			t.Fatalf("RunRunner should not be called on SSM timeout")
		}
		if !runner.poweroffCalled || runner.bootTimingCalls != 1 {
			t.Fatalf("expected cleanup on SSM timeout: poweroff=%v timing=%d", runner.poweroffCalled, runner.bootTimingCalls)
		}
		calls := logFlusher.snapshot()
		if len(calls) != 1 {
			t.Fatalf("got %d PutLog calls, want 1", len(calls))
		}
		if calls[0].logGroup != "/aws/runlet/timeout" || calls[0].streamName != "i-timeout" {
			t.Fatalf("unexpected PutLog target: group=%q stream=%q", calls[0].logGroup, calls[0].streamName)
		}
		if !strings.Contains(calls[0].message, "boot timing ok") {
			t.Fatalf("expected boot timing in flushed logs: %q", calls[0].message)
		}
	})

	t.Run("prepare runner fs failure prevents RunRunner and still flushes logs", func(t *testing.T) {
		events := &eventLog{}
		runner := &fakeRunner{
			prepErr: errors.New("squashfs mount failed"),
			events:  events,
		}
		ssmClient := &fakeSSM{
			results: []ssmResult{{val: "jit-secret-value"}},
			events:  events,
		}
		logFlusher := &fakeLogFlusher{events: events}
		var out bytes.Buffer
		logPath := filepath.Join(t.TempDir(), "bootstrap.log")
		logFile, err := os.Create(logPath)
		if err != nil {
			t.Fatalf("create temp log file: %v", err)
		}
		defer logFile.Close()

		ag := &Agent{
			Metadata: &fakeMetadata{
				meta: Metadata{
					InstanceID: "i-prep-fail",
					Region:     "us-west-2",
					UserData:   "RUNNER_LOG_GROUP=/aws/runlet/prep-fail\n",
				},
			},
			Runner:            runner,
			PollInterval:      5 * time.Millisecond,
			PollTimeout:       time.Second,
			DeleteWaitTimeout: 50 * time.Millisecond,
			LogFile:           logPath,
			Output:            io.MultiWriter(&out, logFile),
			NewSSM: func(ctx context.Context, region string) (SSMClient, error) {
				return ssmClient, nil
			},
			NewLogs: func(ctx context.Context, region string) (LogFlusher, error) {
				return logFlusher, nil
			},
		}

		err = ag.Run(context.Background())
		if err == nil || !strings.Contains(err.Error(), "squashfs mount failed") {
			t.Fatalf("expected prepare runner fs error, got %v", err)
		}
		if runner.jitReceived != "" || slices.Contains(events.snapshot(), "run-runner") {
			t.Fatalf("RunRunner must not run when PrepareRunnerFS fails")
		}
		if !runner.poweroffCalled || runner.bootTimingCalls != 1 {
			t.Fatalf("expected cleanup on PrepareRunnerFS failure: poweroff=%v timing=%d", runner.poweroffCalled, runner.bootTimingCalls)
		}
		calls := logFlusher.snapshot()
		if len(calls) != 1 || calls[0].logGroup != "/aws/runlet/prep-fail" || calls[0].streamName != "i-prep-fail" {
			t.Fatalf("unexpected PutLog calls on PrepareRunnerFS failure: %+v", calls)
		}
	})

	t.Run("ssm init failure lazily initializes logs client for cleanup flush", func(t *testing.T) {
		events := &eventLog{}
		runner := &fakeRunner{events: events}
		logFlusher := &fakeLogFlusher{events: events}
		var out bytes.Buffer
		logPath := filepath.Join(t.TempDir(), "bootstrap.log")
		logFile, err := os.Create(logPath)
		if err != nil {
			t.Fatalf("create temp log file: %v", err)
		}
		defer logFile.Close()

		ag := &Agent{
			Metadata: &fakeMetadata{
				meta: Metadata{
					InstanceID: "i-ssm-fail",
					Region:     "us-east-2",
					UserData:   "RUNNER_LOG_GROUP=/aws/runlet/ssm-fail\n",
				},
			},
			Runner:            runner,
			PollInterval:      5 * time.Millisecond,
			PollTimeout:       50 * time.Millisecond,
			DeleteWaitTimeout: 50 * time.Millisecond,
			LogFile:           logPath,
			Output:            io.MultiWriter(&out, logFile),
			NewSSM: func(ctx context.Context, region string) (SSMClient, error) {
				return nil, errors.New("ssm unavailable")
			},
			NewLogs: func(ctx context.Context, region string) (LogFlusher, error) {
				return logFlusher, nil
			},
		}

		err = ag.Run(context.Background())
		if err == nil || !strings.Contains(err.Error(), "ssm unavailable") {
			t.Fatalf("expected ssm init error, got %v", err)
		}
		if !runner.poweroffCalled || runner.bootTimingCalls != 1 {
			t.Fatalf("expected cleanup on SSM init failure: poweroff=%v timing=%d", runner.poweroffCalled, runner.bootTimingCalls)
		}
		calls := logFlusher.snapshot()
		if len(calls) != 1 || calls[0].logGroup != "/aws/runlet/ssm-fail" || calls[0].streamName != "i-ssm-fail" {
			t.Fatalf("unexpected PutLog calls on SSM init failure: %+v", calls)
		}
	})

	t.Run("nil NewLogs skips CloudWatch flush cleanly", func(t *testing.T) {
		events := &eventLog{}
		runner := &fakeRunner{events: events}
		ssmClient := &fakeSSM{
			results: []ssmResult{{val: "jit-ok"}},
			events:  events,
		}
		var out bytes.Buffer

		ag := &Agent{
			Metadata: &fakeMetadata{
				meta: Metadata{
					InstanceID: "i-no-logs",
					Region:     "us-east-1",
					UserData:   "RUNNER_LOG_GROUP=/aws/runlet/no-logs\n",
				},
			},
			Runner:            runner,
			PollInterval:      5 * time.Millisecond,
			PollTimeout:       time.Second,
			DeleteWaitTimeout: 50 * time.Millisecond,
			LogFile:           filepath.Join(t.TempDir(), "bootstrap.log"),
			Output:            &out,
			NewSSM: func(ctx context.Context, region string) (SSMClient, error) {
				return ssmClient, nil
			},
		}

		if err := ag.Run(context.Background()); err != nil {
			t.Fatalf("expected nil error with nil NewLogs, got %v", err)
		}
		if !runner.poweroffCalled {
			t.Fatalf("expected poweroff to be called")
		}
	})
}

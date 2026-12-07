package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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

type fakeRunner struct {
	mu              sync.Mutex
	ttlArmed        int
	growCalled      bool
	jitReceived     string
	runErr          error
	flushRegion     string
	flushLogGroup   string
	flushInstanceID string
	flushLogFile    string
	flushCalled     bool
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

func (r *fakeRunner) FlushLogs(region, logGroup, instanceID, logFile string) error {
	r.mu.Lock()
	r.flushCalled = true
	r.flushRegion = region
	r.flushLogGroup = logGroup
	r.flushInstanceID = instanceID
	r.flushLogFile = logFile
	r.mu.Unlock()
	if r.events != nil {
		r.events.add("flush-logs")
	}
	return nil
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
	runner := &fakeRunner{events: events}
	var out bytes.Buffer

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
		LogFile:           "/tmp/test-bootstrap.log",
		Output:            &out,
		NewSSM: func(ctx context.Context, region string) (SSMClient, error) {
			if region != "us-east-1" {
				t.Fatalf("got region=%q, want us-east-1", region)
			}
			return ssmClient, nil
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
	if runner.ttlArmed != 45 || !runner.growCalled {
		t.Fatalf("expected ArmTTL(45) and GrowRootFS(), got ttl=%d grow=%v", runner.ttlArmed, runner.growCalled)
	}
	if !runner.flushCalled || !runner.poweroffCalled || runner.bootTimingCalls != 1 {
		t.Fatalf("cleanup not fully invoked: flush=%v poweroff=%v timing=%d", runner.flushCalled, runner.poweroffCalled, runner.bootTimingCalls)
	}
	if runner.flushRegion != "us-east-1" || runner.flushLogGroup != "/aws/runlet/runners" || runner.flushInstanceID != "i-12345" || runner.flushLogFile != "/tmp/test-bootstrap.log" {
		t.Fatalf("unexpected FlushLogs args: region=%q group=%q id=%q file=%q", runner.flushRegion, runner.flushLogGroup, runner.flushInstanceID, runner.flushLogFile)
	}

	ssmClient.mu.Lock()
	deleted := append([]string(nil), ssmClient.deleted...)
	ssmClient.mu.Unlock()
	if !slices.Equal(deleted, []string{"/runlet/jit/i-12345"}) {
		t.Fatalf("got deleted=%v, want [/runlet/jit/i-12345]", deleted)
	}

	ev := events.snapshot()
	delIdx := slices.Index(ev, "delete:/runlet/jit/i-12345")
	timingIdx := slices.Index(ev, "boot-timing")
	flushIdx := slices.Index(ev, "flush-logs")
	poweroffIdx := slices.Index(ev, "poweroff")
	if delIdx == -1 || timingIdx == -1 || flushIdx == -1 || poweroffIdx == -1 {
		t.Fatalf("missing lifecycle events in %v", ev)
	}
	if !(delIdx < timingIdx && timingIdx < flushIdx && flushIdx < poweroffIdx) {
		t.Fatalf("unexpected cleanup ordering: %v", ev)
	}
}

func TestAgentRunErrorPaths(t *testing.T) {
	t.Run("metadata failure still runs cleanup without panic", func(t *testing.T) {
		events := &eventLog{}
		runner := &fakeRunner{events: events}
		var out bytes.Buffer

		ag := &Agent{
			Metadata:          &fakeMetadata{err: errors.New("imds unreachable")},
			Runner:            runner,
			PollInterval:      5 * time.Millisecond,
			PollTimeout:       50 * time.Millisecond,
			DeleteWaitTimeout: 50 * time.Millisecond,
			LogFile:           "/tmp/test-bootstrap.log",
			Output:            &out,
			NewSSM: func(ctx context.Context, region string) (SSMClient, error) {
				t.Fatalf("NewSSM should not be called when metadata fails")
				return nil, nil
			},
		}

		err := ag.Run(context.Background())
		if err == nil {
			t.Fatalf("expected error on metadata failure, got nil")
		}
		if !runner.flushCalled || !runner.poweroffCalled || runner.bootTimingCalls != 1 {
			t.Fatalf("expected cleanup on metadata failure: flush=%v poweroff=%v timing=%d", runner.flushCalled, runner.poweroffCalled, runner.bootTimingCalls)
		}
		if runner.flushRegion != "" || runner.flushInstanceID != "" {
			t.Fatalf("expected empty region/instanceID on metadata failure, got region=%q id=%q", runner.flushRegion, runner.flushInstanceID)
		}
		if !slices.Equal(events.snapshot(), []string{"boot-timing", "flush-logs", "poweroff"}) {
			t.Fatalf("unexpected event order: %v", events.snapshot())
		}
	})

	t.Run("ssm poll timeout still runs cleanup", func(t *testing.T) {
		events := &eventLog{}
		runner := &fakeRunner{events: events}
		ssmClient := &fakeSSM{events: events}
		var out bytes.Buffer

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
			LogFile:           "/tmp/test-bootstrap.log",
			Output:            &out,
			NewSSM: func(ctx context.Context, region string) (SSMClient, error) {
				return ssmClient, nil
			},
		}

		err := ag.Run(context.Background())
		if err == nil {
			t.Fatalf("expected ssm timeout error, got nil")
		}
		if runner.jitReceived != "" {
			t.Fatalf("RunRunner should not be called on SSM timeout")
		}
		if !runner.flushCalled || !runner.poweroffCalled || runner.bootTimingCalls != 1 {
			t.Fatalf("expected cleanup on SSM timeout: flush=%v poweroff=%v timing=%d", runner.flushCalled, runner.poweroffCalled, runner.bootTimingCalls)
		}
		if runner.flushRegion != "eu-west-1" || runner.flushLogGroup != "/aws/runlet/timeout" || runner.flushInstanceID != "i-timeout" {
			t.Fatalf("unexpected FlushLogs args: region=%q group=%q id=%q", runner.flushRegion, runner.flushLogGroup, runner.flushInstanceID)
		}
	})
}

//go:build !linux

package agent

import (
	"context"
	"fmt"
	"io"
)

type stubRunner struct{}

func NewSystemRunner() CommandRunner {
	return &stubRunner{}
}

func (r *stubRunner) ArmTTL(ttlMinutes int) error {
	return fmt.Errorf("system runner is only supported on linux")
}

func (r *stubRunner) GrowRootFS() error {
	return fmt.Errorf("system runner is only supported on linux")
}

func (r *stubRunner) RunRunner(ctx context.Context, jitConfig string, stdout, stderr io.Writer) error {
	return fmt.Errorf("system runner is only supported on linux")
}

func (r *stubRunner) FlushLogs(region, logGroup, instanceID, logFile string) error {
	return nil
}

func (r *stubRunner) Poweroff() error {
	return fmt.Errorf("system runner is only supported on linux")
}

func (r *stubRunner) LogBootTiming(w io.Writer) {}

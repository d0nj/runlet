//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	runnerUser          = "runner"
	runnerDir           = "/opt/actions-runner"
	runnerScript        = "/opt/actions-runner/run.sh"
	maxTailLogLines     = 200
	cloudWatchFlushWait = 10 * time.Second
)

type systemRunner struct{}

func NewSystemRunner() CommandRunner {
	return &systemRunner{}
}

func (r *systemRunner) ArmTTL(ttlMinutes int) error {
	if ttlMinutes <= 0 {
		return nil
	}
	durationArg := fmt.Sprintf("--on-active=%dm", ttlMinutes)
	cmd := exec.Command("systemd-run", "--unit=runlet-ttl", durationArg, "/usr/sbin/poweroff")
	if err := cmd.Run(); err == nil {
		return nil
	}
	fallback := exec.Command("shutdown", "-h", fmt.Sprintf("+%d", ttlMinutes))
	if err := fallback.Run(); err != nil {
		return fmt.Errorf("arm ttl via systemd-run and shutdown fallback: %w", err)
	}
	return nil
}

func (r *systemRunner) GrowRootFS() error {
	out, err := exec.Command("findmnt", "-n", "-o", "SOURCE", "/").Output()
	if err != nil {
		return fmt.Errorf("findmnt /: %w", err)
	}
	source := strings.TrimSpace(string(out))
	if idx := strings.Index(source, "["); idx >= 0 {
		source = source[:idx]
	}
	disk, part, ok := splitBlockPartition(source)
	if !ok {
		return nil
	}

	if growpartPath, err := exec.LookPath("growpart"); err == nil {
		_ = exec.Command(growpartPath, disk, part).Run()
	}
	if resizePath, err := exec.LookPath("resize2fs"); err == nil {
		if err := exec.Command(resizePath, source).Run(); err != nil {
			return fmt.Errorf("resize2fs %s: %w", source, err)
		}
	}
	return nil
}

func (r *systemRunner) RunRunner(ctx context.Context, jitConfig string, stdout, stderr io.Writer) error {
	account, err := user.Lookup(runnerUser)
	if err != nil {
		return fmt.Errorf("lookup user %s: %w", runnerUser, err)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return fmt.Errorf("parse uid %q: %w", account.Uid, err)
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return fmt.Errorf("parse gid %q: %w", account.Gid, err)
	}
	groupStrs, err := account.GroupIds()
	if err != nil {
		return fmt.Errorf("lookup supplementary groups for %s: %w", runnerUser, err)
	}
	groups := make([]uint32, 0, len(groupStrs))
	for _, gs := range groupStrs {
		parsedGID, parseErr := strconv.ParseUint(gs, 10, 32)
		if parseErr != nil {
			return fmt.Errorf("parse supplementary gid %q: %w", gs, parseErr)
		}
		groups = append(groups, uint32(parsedGID))
	}

	syscall.Umask(0022)

	cmd := exec.CommandContext(ctx, runnerScript, "--jitconfig", jitConfig)
	cmd.Dir = runnerDir
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{
			Uid:    uint32(uid),
			Gid:    uint32(gid),
			Groups: groups,
		},
	}
	cmd.Env = []string{
		"PATH=/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=/home/runner",
		"USER=runner",
		"LOGNAME=runner",
		"ImageOS=ubuntu24",
		"ImageVersion=24.04",
		"RUNNER_TOOL_CACHE=/opt/hostedtoolcache",
		"DEBIAN_FRONTEND=noninteractive",
	}

	return cmd.Run()
}

type cwLogEvent struct {
	Timestamp int64  `json:"timestamp"`
	Message   string `json:"message"`
}

func (r *systemRunner) FlushLogs(region, logGroup, instanceID, logFile string) error {
	if region == "" || logGroup == "" || instanceID == "" || logFile == "" {
		return nil
	}
	awsPath, err := exec.LookPath("aws")
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(logFile)
	if err != nil || len(raw) == 0 {
		return nil
	}

	tailText := tailLines(string(raw), maxTailLogLines)
	if strings.TrimSpace(tailText) == "" {
		return nil
	}

	payload, err := json.Marshal([]cwLogEvent{{
		Timestamp: time.Now().UnixMilli(),
		Message:   tailText,
	}})
	if err != nil {
		return fmt.Errorf("marshal cloudwatch log events: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), cloudWatchFlushWait)
	defer cancel()

	_ = exec.CommandContext(
		ctx,
		awsPath,
		"logs",
		"create-log-stream",
		"--region", region,
		"--log-group-name", logGroup,
		"--log-stream-name", instanceID,
	).Run()

	if err := exec.CommandContext(
		ctx,
		awsPath,
		"logs",
		"put-log-events",
		"--region", region,
		"--log-group-name", logGroup,
		"--log-stream-name", instanceID,
		"--log-events", string(payload),
	).Run(); err != nil {
		return fmt.Errorf("put cloudwatch log events: %w", err)
	}
	return nil
}

func (r *systemRunner) Poweroff() error {
	if err := exec.Command("/usr/sbin/poweroff").Run(); err == nil {
		return nil
	}
	if err := exec.Command("shutdown", "-h", "now").Run(); err != nil {
		return fmt.Errorf("poweroff failed: %w", err)
	}
	return nil
}

func (r *systemRunner) LogBootTiming(w io.Writer) {
	if w == nil {
		return
	}
	logLine(w, "boot uptime=%s", readProcUptime())

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemd-analyze").CombinedOutput()
	if err == nil {
		summary := strings.TrimSpace(string(out))
		if summary != "" {
			logLine(w, "systemd-analyze: %s", strings.ReplaceAll(summary, "\n", " | "))
		}
	}
}

func splitBlockPartition(source string) (string, string, bool) {
	if !strings.HasPrefix(source, "/dev/") {
		return "", "", false
	}
	idx := len(source)
	for idx > 0 && source[idx-1] >= '0' && source[idx-1] <= '9' {
		idx--
	}
	if idx == len(source) || idx == 0 {
		return "", "", false
	}
	part := source[idx:]
	base := source[:idx]
	if len(base) >= 2 && base[len(base)-1] == 'p' && base[len(base)-2] >= '0' && base[len(base)-2] <= '9' {
		return base[:len(base)-1], part, true
	}
	return base, part, true
}

func tailLines(content string, maxLines int) string {
	lines := strings.Split(content, "\n")
	if len(lines) <= maxLines {
		return content
	}
	return strings.Join(lines[len(lines)-maxLines:], "\n")
}

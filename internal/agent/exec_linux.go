//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	runnerUser           = "runner"
	runnerDir            = "/opt/actions-runner"
	runnerScript         = "/opt/actions-runner/run.sh"
	runnerSquashFS       = "/opt/actions-runner.sqfs"
	overlayLowerDir      = "/run/runlet-runner/lower"
	overlayUpperDir      = "/var/lib/runlet-overlay/upper"
	overlayWorkDir       = "/var/lib/runlet-overlay/work"
	squashPreReadChunk   = 1 << 20
	squashPreReadWorkers = 16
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

func (r *systemRunner) PrepareRunnerFS() error {
	info, err := os.Stat(runnerSquashFS)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat %s: %w", runnerSquashFS, err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return fmt.Errorf("invalid squashfs image %s: mode=%s size=%d", runnerSquashFS, info.Mode(), info.Size())
	}

	if err := preReadFile(runnerSquashFS, info.Size()); err != nil {
		return err
	}

	for _, dir := range []string{overlayLowerDir, overlayUpperDir, overlayWorkDir, runnerDir} {
		if mkErr := os.MkdirAll(dir, 0755); mkErr != nil {
			return fmt.Errorf("mkdir %s: %w", dir, mkErr)
		}
	}

	if out, mountErr := exec.Command("mount", "-t", "squashfs", "-o", "ro,loop", runnerSquashFS, overlayLowerDir).CombinedOutput(); mountErr != nil {
		return fmt.Errorf("mount squashfs %s: %w: %s", runnerSquashFS, mountErr, strings.TrimSpace(string(out)))
	}

	overlayOpts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", overlayLowerDir, overlayUpperDir, overlayWorkDir)
	if out, mountErr := exec.Command("mount", "-t", "overlay", "overlay", "-o", overlayOpts, runnerDir).CombinedOutput(); mountErr != nil {
		return fmt.Errorf("mount overlay %s: %w: %s", runnerDir, mountErr, strings.TrimSpace(string(out)))
	}

	if account, lookupErr := user.Lookup(runnerUser); lookupErr == nil {
		uid, uidErr := strconv.Atoi(account.Uid)
		gid, gidErr := strconv.Atoi(account.Gid)
		if uidErr == nil && gidErr == nil {
			if chownErr := os.Chown(overlayUpperDir, uid, gid); chownErr != nil {
				return fmt.Errorf("chown %s: %w", overlayUpperDir, chownErr)
			}
			if chownErr := os.Chown(runnerDir, uid, gid); chownErr != nil {
				return fmt.Errorf("chown %s: %w", runnerDir, chownErr)
			}
		}
	}

	return nil
}

func preReadFile(path string, size int64) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()

	chunks := (size + squashPreReadChunk - 1) / squashPreReadChunk
	workers := squashPreReadWorkers
	if int64(workers) > chunks {
		workers = int(chunks)
	}
	if workers <= 0 {
		return nil
	}

	var next atomic.Int64
	var errMu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	wg.Add(workers)

	for range workers {
		go func() {
			defer wg.Done()
			buf := make([]byte, squashPreReadChunk)
			for {
				idx := next.Add(1) - 1
				if idx >= chunks {
					return
				}
				offset := idx * squashPreReadChunk
				readSize := size - offset
				if readSize > squashPreReadChunk {
					readSize = squashPreReadChunk
				}
				if _, readErr := f.ReadAt(buf[:readSize], offset); readErr != nil && !errors.Is(readErr, io.EOF) {
					errMu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("read %s at %d: %w", path, offset, readErr)
					}
					errMu.Unlock()
					return
				}
			}
		}()
	}

	wg.Wait()
	return firstErr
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

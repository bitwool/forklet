package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bitwool/forklet/internal/logx"
)

// ErrAlreadyRunning indicates another Forklet instance holds the runtime directory lock.
var ErrAlreadyRunning = errors.New("Forklet 已在运行，请勿重复启动")

// InstanceLock holds an advisory flock ensuring only one Forklet process uses a runtime directory.
type InstanceLock struct {
	file *os.File
}

// AcquireInstanceLock acquires a non-blocking exclusive flock on runtimeDir/forklet.lock.
func AcquireInstanceLock(runtimeDir string) (*InstanceLock, error) {
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(runtimeDir, "forklet.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrAlreadyRunning
		}
		return nil, fmt.Errorf("获取实例锁失败: %w", err)
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
	return &InstanceLock{file: f}, nil
}

// Release unlocks and closes the instance lock file.
func (l *InstanceLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}

func pidFilePath(runtimeDir string) string {
	return filepath.Join(runtimeDir, "mihomo.pid")
}

func writePIDFile(runtimeDir string, pid int) {
	if pid <= 0 {
		return
	}
	_ = os.WriteFile(pidFilePath(runtimeDir), []byte(strconv.Itoa(pid)+"\n"), 0o600)
}

func removePIDFile(runtimeDir string) {
	_ = os.Remove(pidFilePath(runtimeDir))
}

// cleanupOrphanCore terminates a stale Mihomo child process left behind by a previous crash.
// It verifies the process name before sending signals so PID reuse cannot harm unrelated processes.
func cleanupOrphanCore(runtimeDir string, logger *logx.Logger) {
	raw, err := os.ReadFile(pidFilePath(runtimeDir))
	if err != nil {
		return
	}
	defer removePIDFile(runtimeDir)

	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 || pid == os.Getpid() {
		return
	}
	if err := syscall.Kill(pid, 0); err != nil {
		return
	}
	if !isMihomoProcess(pid) {
		return
	}

	_ = syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			if logger != nil {
				logger.Warn("", 0, "orphan_core_cleaned", fmt.Sprintf("pid=%d", pid))
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	if logger != nil {
		logger.Warn("", 0, "orphan_core_killed", fmt.Sprintf("pid=%d", pid))
	}
}

func isMihomoProcess(pid int) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if err != nil {
		return false
	}
	comm := strings.ToLower(strings.TrimSpace(string(out)))
	return strings.Contains(comm, "mihomo")
}

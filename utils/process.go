package utils

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	killWaitTimeout = 5 * time.Second
	// pidfdPollSlice bounds one poll so ctx cancellation is honored.
	pidfdPollSlice = 100 * time.Millisecond
)

// WritePIDFile writes pid to path atomically.
func WritePIDFile(path string, pid int) error {
	return AtomicWriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0o600, NoSync)
}

// ReadPIDFile reads a PID integer from path.
func ReadPIDFile(path string) (int, error) {
	data, err := os.ReadFile(path) //nolint:gosec // internal runtime path
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, fmt.Errorf("parse PID from %s: %w", path, err)
	}
	return pid, nil
}

// IsProcessAlive treats EPERM as alive: the process exists, this one lacks signal permission.
func IsProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// VerifyProcessCmdline matches pid against a whole expectArg argument in /proc/<pid>/cmdline.
func VerifyProcessCmdline(pid int, expectArg string) bool {
	if pid <= 0 {
		return false
	}
	if match, err := verifyProcessCmdline(pid, expectArg); err == nil {
		return match
	}
	return IsProcessAlive(pid)
}

// TerminateProcess verifies pid matches expectArg, sends SIGTERM, waits gracePeriod, then SIGKILLs; a canceled ctx shortens neither wait.
func TerminateProcess(ctx context.Context, pid int, expectArg string, gracePeriod time.Duration) error {
	ctx = context.WithoutCancel(ctx)
	// Opened before the match: on Linux proc holds a pidfd, so no signal reaches a recycled pid.
	proc, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("find process %d: %w", pid, err)
	}
	defer proc.Release() //nolint:errcheck

	match, err := verifyProcessForTermination(pid, expectArg)
	if err != nil || !match {
		return err
	}
	if proc.Signal(syscall.SIGTERM) == nil && waitExit(ctx, proc, pid, gracePeriod) == nil {
		return nil
	}
	if errors.Is(proc.WithHandle(func(uintptr) {}), os.ErrNoHandle) {
		if match, err = verifyProcessForTermination(pid, expectArg); err != nil || !match {
			return err
		}
	}
	_ = proc.Kill()
	return waitExit(ctx, proc, pid, killWaitTimeout)
}

// WaitProcessExit blocks until pid exits, the timeout elapses, or ctx ends.
func WaitProcessExit(ctx context.Context, pid int, timeout time.Duration) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("find process %d: %w", pid, err)
	}
	defer proc.Release() //nolint:errcheck
	return waitExit(ctx, proc, pid, timeout)
}

// waitExit lets the kernel report the exit through proc's pidfd, and polls the pid where the OS has none.
func waitExit(ctx context.Context, proc *os.Process, pid int, timeout time.Duration) error {
	var waitErr error
	if err := proc.WithHandle(func(fd uintptr) { waitErr = waitPidfd(ctx, int32(fd), timeout) }); err == nil { //nolint:gosec // a pidfd is a small non-negative descriptor
		return waitErr
	}
	return WaitFor(ctx, timeout, time.Millisecond, func() (bool, error) {
		return !IsProcessAlive(pid), nil
	})
}

func waitPidfd(ctx context.Context, fd int32, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("timeout after %s", timeout)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := unix.Poll([]unix.PollFd{{Fd: fd, Events: unix.POLLIN}}, int(min(remaining, pidfdPollSlice).Milliseconds()))
		if err != nil && !errors.Is(err, unix.EINTR) {
			return fmt.Errorf("poll pidfd: %w", err)
		}
		if n > 0 {
			return nil
		}
	}
}

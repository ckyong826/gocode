//go:build linux

package tool

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"
)

func killGroup(pid int) error {
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return nil
}

// The group leader remains unreaped until cleanup, so its PID cannot be
// recycled before signalling its group. Detached descendants are not contained.
func runProcess(_ context.Context, cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var mu sync.Mutex
	cleaned := false
	cmd.Cancel = func() error {
		mu.Lock()
		defer mu.Unlock()
		if cleaned {
			return os.ErrProcessDone
		}
		return killGroup(cmd.Process.Pid)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// waitid(P_PID, pid, siginfo, WEXITED|WNOWAIT, NULL) observes the
	// leader exit without reaping it. Go's Wait subsequently owns the reap
	// and I/O cleanup. Linux siginfo_t is 128 bytes.
	var info [16]uint64
	const pPID = 1
	var waitErr error
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, pPID, uintptr(cmd.Process.Pid), uintptr(unsafe.Pointer(&info[0])), syscall.WEXITED|syscall.WNOWAIT, 0, 0)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			waitErr = errno
		}
		break
	}
	// Serialize cleanup with CommandContext cancellation. Once marked
	// cleaned, the watcher cannot signal a potentially recycled group ID.
	mu.Lock()
	cleaned = true
	cleanupErr := finishGroup(waitErr, func() error {
		return killGroup(cmd.Process.Pid)
	})
	mu.Unlock()
	return errors.Join(cleanupErr, cmd.Wait())
}

// ECHILD means the leader is no longer our waitable child. Its numeric PID
// may have been reused; do not signal that group. Other wait errors are
// retained while attempting cleanup of the still-owned child.
func finishGroup(waitErr error, signal func() error) error {
	if errors.Is(waitErr, syscall.ECHILD) {
		return waitErr
	}
	killErr := signal()
	if errors.Is(killErr, os.ErrProcessDone) {
		killErr = nil
	}
	return errors.Join(waitErr, killErr)
}

//go:build windows

package tool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Start suspended so no user code can create a child before assignment.
// The job owns descendants and kills them on normal exit and cancellation.
func runProcess(ctx context.Context, cmd *exec.Cmd) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(job)
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	var mu sync.Mutex
	cleaned := false
	cmd.Cancel = func() error {
		mu.Lock()
		defer mu.Unlock()
		if cleaned {
			return os.ErrProcessDone
		}
		return windows.TerminateJobObject(job, 1)
	}
	mu.Lock()
	if err := cmd.Start(); err != nil {
		mu.Unlock()
		return err
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	if err == nil {
		defer windows.CloseHandle(process)
		err = windows.AssignProcessToJobObject(job, process)
	}
	if err == nil {
		err = resumePrimaryThread(ctx, uint32(cmd.Process.Pid))
	}
	if err != nil {
		// Fail closed: do not run a shell without job ownership.
		cleaned = true
		killErr := cmd.Process.Kill()
		jobErr := windows.TerminateJobObject(job, 1)
		mu.Unlock()
		return errors.Join(fmt.Errorf("initialize shell job: %w", err), killErr, jobErr, cmd.Wait())
	}
	mu.Unlock()

	// Observe leader exit before Go waits on inherited output pipes.
	_, waitErr := windows.WaitForSingleObject(process, windows.INFINITE)
	mu.Lock()
	cleaned = true
	killErr := windows.TerminateJobObject(job, 1)
	mu.Unlock()
	drainErr := waitJobEmpty(job)
	return errors.Join(waitErr, killErr, drainErr, cmd.Wait())
}

// Go closes the initial thread handle after CreateProcess. A suspended child
// has not executed user code; find its primary thread using the documented
// thread snapshot API, then resume only after successful job assignment.
func resumePrimaryThread(ctx context.Context, pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(thread)
		if err := ctx.Err(); err != nil {
			return err
		}
		count, err := windows.ResumeThread(thread)
		if err != nil {
			return err
		}
		if count != 1 {
			return errors.New("unexpected initial thread suspension count")
		}
		return nil
	}
	return errors.New("suspended shell thread not found")
}

// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION (Win32).
type jobAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

func waitJobEmpty(job windows.Handle) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		var accounting jobAccounting
		if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), nil); err != nil {
			return err
		}
		if accounting.ActiveProcesses == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("shell job descendants did not terminate")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

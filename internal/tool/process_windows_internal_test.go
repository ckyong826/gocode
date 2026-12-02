//go:build windows

package tool

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestN015_CancelBeforeResume(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/c", "exit 0")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := resumePrimaryThread(ctx, uint32(cmd.Process.Pid)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled suspended process was not rejected: %v", err)
	}
}

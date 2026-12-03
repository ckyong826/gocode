package update

import (
	"context"
	"io"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestWindowsInstallerSurvivesCancellation(t *testing.T) {
	if os.Getenv("GOCODE_TEST_INSTALLER_CHILD") == "1" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil || string(data) != "finish" {
			os.Exit(2)
		}
		os.Exit(0)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := installerCommand(ctx, exe, "-test.run=^TestWindowsInstallerSurvivesCancellation$")
	if cmd.Cancel != nil || cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&syscall.CREATE_NEW_PROCESS_GROUP == 0 {
		t.Fatal("Windows installer must survive context cancellation and use a separate console process group")
	}
	t.Setenv("GOCODE_TEST_INSTALLER_CHILD", "1")
	cmd.Env = os.Environ()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	cancel()
	if _, err := io.WriteString(stdin, "finish"); err != nil {
		t.Fatal(err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("installer did not finish after cancellation")
	}
}

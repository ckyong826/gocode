//go:build windows

package tool_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
	"golang.org/x/sys/windows"
)

func TestWindowsJobDescendantCleanup(t *testing.T) {
	for _, cancelRun := range []bool{false, true} {
		root := t.TempDir()
		registry, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
		if err != nil {
			t.Fatal(err)
		}
		executor, err := tool.NewExecutor(registry, tool.ModeFullAccess, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		command := `$p=Start-Process -FilePath cmd.exe -ArgumentList '/c ping -n 30 127.0.0.1' -WindowStyle Hidden -PassThru; Set-Content -Path child.pid -Value $p.Id`
		if cancelRun {
			command += "; Start-Sleep -Seconds 30"
		}
		args := `{"command":` + strconv.Quote(command) + `}`
		done := make(chan error, 1)
		go func() {
			result, err := executor.Execute(ctx, provider.ToolCall{ID: "job", Name: "shell", ArgumentsJSON: args})
			if err == nil && result.IsError() {
				err = &testJobError{result.Content}
			}
			done <- err
		}()
		var data []byte
		deadline := time.Now().Add(10 * time.Second)
		for {
			data, _ = os.ReadFile(filepath.Join(root, "child.pid"))
			if strings.TrimSpace(string(data)) != "" {
				break
			}
			if time.Now().After(deadline) {
				cancel()
				<-done
				t.Fatal("shell did not start descendant")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if cancelRun {
			cancel()
		}
		select {
		case err := <-done:
			if (!cancelRun && err != nil) || (cancelRun && err != context.Canceled) {
				cancel()
				t.Fatalf("shell completion: %v", err)
			}
		case <-time.After(10 * time.Second):
			cancel()
			t.Fatal("shell did not finish")
		}
		cancel()
		pid, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32)
		if err != nil {
			t.Fatal(err)
		}
		process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
		if err == windows.ERROR_INVALID_PARAMETER {
			continue // PID no longer exists.
		}
		if err != nil {
			t.Fatal(err)
		}
		state, err := windows.WaitForSingleObject(process, 1000)
		windows.CloseHandle(process)
		if err != nil || state != windows.WAIT_OBJECT_0 {
			t.Fatalf("descendant survived: state=%d err=%v", state, err)
		}
	}
}

type testJobError struct{ message string }

func (e *testJobError) Error() string { return e.message }

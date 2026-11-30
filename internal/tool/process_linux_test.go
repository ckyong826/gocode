//go:build linux

package tool_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/testutil"
	"github.com/ckyong826/gocode/internal/tool"
)

func readChildPID(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return 0, errors.New("invalid child PID")
	}
	return pid, nil
}

func waitForChildExit(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		// A process may disappear between opening and reading its proc file.
		if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		// A zombie is terminated but may not yet have been reaped by init.
		end := strings.LastIndex(string(stat), ")")
		if end >= 0 && strings.HasPrefix(string(stat)[end+1:], " Z ") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("background group member survived cleanup")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLinuxGroupCleanupOnLeaderExit(t *testing.T) {
	root := testutil.Workspace(t, nil)
	e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
	result := invoke(t, e, "shell", map[string]any{"command": "sleep 30 >/dev/null 2>&1 & echo $! > child.pid"})
	if result.IsError() {
		t.Fatalf("shell failed: %+v", result)
	}
	pid, err := readChildPID(filepath.Join(root, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	waitForChildExit(t, pid)
}

func TestLinuxGroupCleanupOnCancellation(t *testing.T) {
	root := testutil.Workspace(t, nil)
	e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := e.Execute(ctx, provider.ToolCall{ID: "cancel-group", Name: "shell", ArgumentsJSON: `{"command":"sleep 30 & echo $! > child.pid; wait"}`})
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	var pid int
	for {
		var err error
		pid, err = readChildPID(filepath.Join(root, "child.pid"))
		if err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("shell exited before cancellation: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not publish a valid PID")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("group cancellation did not return")
	}
	waitForChildExit(t, pid)
}

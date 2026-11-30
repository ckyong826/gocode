//go:build linux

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
	"github.com/ckyong826/gocode/internal/testutil"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestLinuxGroupCleanupOnLeaderExit(t *testing.T) {
	root := testutil.Workspace(t, nil)
	e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
	// The child inherits the group but closes the shell output pipes.
	result := invoke(t, e, "shell", map[string]any{"command": "sleep 30 >/dev/null 2>&1 & echo $! > child.pid"})
	if result.IsError() {
		t.Fatalf("shell failed: %+v", result)
	}
	data, err := os.ReadFile(filepath.Join(root, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if os.IsNotExist(err) {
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
			t.Fatal("background group member survived leader exit")
		}
		time.Sleep(10 * time.Millisecond)
	}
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
	for {
		if _, err := os.Stat(filepath.Join(root, "child.pid")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("cancellation: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("group cancellation did not return")
	}
	data, err := os.ReadFile(filepath.Join(root, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid := strings.TrimSpace(string(data))
	deadline = time.Now().Add(3 * time.Second)
	for {
		stat, err := os.ReadFile("/proc/" + pid + "/stat")
		if os.IsNotExist(err) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		end := strings.LastIndex(string(stat), ")")
		if end >= 0 && strings.HasPrefix(string(stat)[end+1:], " Z ") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("group child survived cancellation")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

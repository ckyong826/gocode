package tool_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestMutationApprovalRejectsChangedTarget(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "target.txt")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(r, tool.ModeDefault, func(context.Context, provider.ToolCall) (bool, error) {
		return true, os.WriteFile(path, []byte("changed by user"), 0600)
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.Execute(context.Background(), provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"target.txt","content":"new"}`})
	if err != nil || result.Status != tool.StatusFailed {
		t.Fatalf("stale approval accepted: %+v %v", result, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "changed by user" {
		t.Fatalf("user change overwritten: %q %v", data, err)
	}
}

func TestMutationApprovalRejectsSameContentReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "target.txt")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(r, tool.ModeDefault, func(context.Context, provider.ToolCall) (bool, error) {
		next := filepath.Join(root, "replacement.txt")
		if err := os.WriteFile(next, []byte("old"), 0600); err != nil {
			return false, err
		}
		if err := os.Remove(path); err != nil {
			return false, err
		}
		return true, os.Rename(next, path)
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.Execute(context.Background(), provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"target.txt","content":"new"}`})
	if err != nil || result.Failure != tool.FailureGuidance {
		t.Fatalf("replaced target received stale approval: %+v %v", result, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "old" {
		t.Fatalf("replacement overwritten: %q %v", data, err)
	}
}

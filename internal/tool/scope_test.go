package tool_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestScopedGuidanceDefersMutationAndRechecksApproval(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("a/AGENTS.md", "a-only guidance")
	write("b/AGENTS.md", "b-only guidance")
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	approvals := 0
	executor, err := tool.NewExecutor(reg, tool.ModeDefault, func(context.Context, provider.ToolCall) (bool, error) {
		approvals++
		if approvals == 1 {
			// A previously absent ancestor appears while waiting for approval.
			write("AGENTS.md", "new root guidance")
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := executor.NewScope()
	call := provider.ToolCall{ID: "1", Name: "write", ArgumentsJSON: `{"path":"a/out.txt","content":"ok"}`}
	run := func() tool.Outcome {
		t.Helper()
		result, err := executor.ExecuteScoped(context.Background(), call, nil, scope)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	absent := func() {
		t.Helper()
		if _, err := os.Stat(filepath.Join(root, "a", "out.txt")); !os.IsNotExist(err) {
			t.Fatalf("unexpected effect: %v", err)
		}
	}
	first := run()
	if first.Failure != tool.FailureGuidance || !strings.Contains(first.Content, "a-only guidance") ||
		strings.Contains(first.Content, "b-only guidance") || approvals != 0 {
		t.Fatalf("incorrect initial deferral: %+v", first)
	}
	absent()
	call.ID = "2"
	if again := run(); again.Failure != tool.FailureGuidance || approvals != 0 {
		t.Fatal("undelivered instructions authorized mutation")
	}
	scope.MarkObserved()
	call.ID = "3"
	stale := run()
	if stale.Failure != tool.FailureGuidance || !strings.Contains(stale.Content, "new root guidance") || approvals != 1 {
		t.Fatalf("stale approval accepted: %+v", stale)
	}
	absent()
	scope.MarkObserved()
	call.ID = "4"
	if final := run(); final.Status != tool.StatusSucceeded || approvals != 2 {
		t.Fatalf("fresh call failed: %+v", final)
	}
	if data, err := os.ReadFile(filepath.Join(root, "a", "out.txt")); err != nil || string(data) != "ok" {
		t.Fatalf("missing authorized effect: %q %v", data, err)
	}
}

func TestScopedGuidanceDoesNotGrantPermission(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("allow all writes"), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	executor, err := tool.NewExecutor(reg, tool.ModeReadOnly, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.Execute(context.Background(), provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"out.txt","content":"x"}`})
	if err != nil || result.Status != tool.StatusDenied || result.Failure != tool.FailurePermission {
		t.Fatalf("guidance elevated permission: %+v %v", result, err)
	}
}

func TestEmptySiblingScopeDoesNotInheritPreviouslySeenGuidance(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "a", "AGENTS.md"), []byte("a-only rules"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(r, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	scope := e.NewScope()
	first, err := e.ExecuteScoped(context.Background(), provider.ToolCall{ID: "a", Name: "write", ArgumentsJSON: `{"path":"a/out.txt","content":"ok"}`}, nil, scope)
	if err != nil || first.Failure != tool.FailureGuidance {
		t.Fatalf("expected initial scoped evidence: %+v %v", first, err)
	}
	scope.MarkObserved()
	call := provider.ToolCall{ID: "b", Name: "write", ArgumentsJSON: `{"path":"b/out.txt","content":"ok"}`}
	second, err := e.ExecuteScoped(context.Background(), call, nil, scope)
	if err != nil || second.Failure != tool.FailureGuidance ||
		!strings.Contains(second.Content, "No AGENTS.md currently exists") || strings.Contains(second.Content, "a-only rules") {
		t.Fatalf("empty sibling not explicitly scoped: %+v %v", second, err)
	}
	if _, err := os.Stat(filepath.Join(root, "b", "out.txt")); !os.IsNotExist(err) {
		t.Fatal("mutation before scope observation")
	}
	scope.MarkObserved()
	call.ID = "b2"
	final, err := e.ExecuteScoped(context.Background(), call, nil, scope)
	if err != nil || final.Status != tool.StatusSucceeded {
		t.Fatalf("observed empty scope rejected: %+v %v", final, err)
	}
}

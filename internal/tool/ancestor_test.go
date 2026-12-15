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

func TestIntermediateAncestorsIncludedAndRevalidated(t *testing.T) {
	repo := t.TempDir()
	root := filepath.Join(repo, "backend", "payment")
	for _, dir := range []string{filepath.Join(repo, ".git"), root, filepath.Join(root, "src")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(dir, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(repo, "root-rule")
	write(filepath.Dir(root), "intermediate-rule")
	write(root, "workspace-rule")
	write(filepath.Join(root, "src"), "src-rule")
	initial, err := tool.LoadInstructions("", root)
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := strings.Index(initial, "root-rule"), strings.Index(initial, "intermediate-rule"), strings.Index(initial, "workspace-rule")
	if a < 0 || b <= a || c <= b || strings.Contains(initial, "src-rule") {
		t.Fatalf("wrong initial ancestor order: %q", initial)
	}
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	approvals := 0
	e, err := tool.NewExecutor(reg, tool.ModeDefault, func(context.Context, provider.ToolCall) (bool, error) {
		approvals++
		if approvals == 1 {
			write(filepath.Dir(root), "changed-intermediate-rule")
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := e.NewScope()
	scope.SetInitial(initial)
	call := provider.ToolCall{ID: "1", Name: "write", ArgumentsJSON: `{"path":"out.txt","content":"ok"}`}
	first, err := e.ExecuteScoped(context.Background(), call, nil, scope)
	if err != nil || first.Failure != tool.FailureGuidance || !strings.Contains(first.Content, "changed-intermediate-rule") || approvals != 1 {
		t.Fatalf("stale ancestor approval not rejected: %+v %v", first, err)
	}
	if _, err := os.Stat(filepath.Join(root, "out.txt")); !os.IsNotExist(err) {
		t.Fatal("mutation before refreshed guidance")
	}
	scope.MarkObserved()
	call.ID = "2"
	second, err := e.ExecuteScoped(context.Background(), call, nil, scope)
	if err != nil || second.Status != tool.StatusSucceeded || approvals != 2 {
		t.Fatalf("fresh approval failed: %+v %v", second, err)
	}
}

func TestPendingGuidanceDeliveredOncePerVersion(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "nested")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "AGENTS.md")
	rules := strings.Repeat("rule-old", 1024)
	if err := os.WriteFile(path, []byte(rules), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(reg, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	scope := e.NewScope()
	call := provider.ToolCall{Name: "write", ArgumentsJSON: `{"path":"nested/out.txt","content":"ok"}`}
	run := func(id string) tool.Outcome {
		t.Helper()
		call.ID = id
		o, err := e.ExecuteScoped(context.Background(), call, nil, scope)
		if err != nil || o.CallID != id {
			t.Fatalf("uncorrelated result: %+v %v", o, err)
		}
		return o
	}
	for i, id := range []string{"a", "b", "c", "d"} {
		o := run(id)
		if o.Failure != tool.FailureGuidance || strings.Contains(o.Content, rules) != (i == 0) || (i > 0 && len(o.Content) > 1024) {
			t.Fatalf("duplicate guidance delivery: call=%s len=%d", id, len(o.Content))
		}
	}
	if err := os.WriteFile(path, []byte("new version"), 0600); err != nil {
		t.Fatal(err)
	}
	if o := run("e"); o.Failure != tool.FailureGuidance || !strings.Contains(o.Content, "new version") {
		t.Fatal("new version was not delivered")
	}
	if err := os.WriteFile(path, []byte(rules), 0600); err != nil {
		t.Fatal(err)
	}
	if o := run("f"); o.Failure != tool.FailureGuidance || strings.Contains(o.Content, rules) {
		t.Fatal("previously delivered version duplicated or executed")
	}
	if _, err := os.Stat(filepath.Join(dir, "out.txt")); !os.IsNotExist(err) {
		t.Fatal("mutation before model observation")
	}
	scope.MarkObserved()
	if o := run("g"); o.Status != tool.StatusSucceeded {
		t.Fatalf("observed latest version rejected: %+v", o)
	}
}

func TestPreviouslyAbsentIntermediateAncestorInvalidatesApproval(t *testing.T) {
	repo := t.TempDir()
	root := filepath.Join(repo, "backend", "payment")
	for _, dir := range []string{filepath.Join(repo, ".git"), root} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	initial, err := tool.LoadInstructions("", root)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	approvals := 0
	e, err := tool.NewExecutor(reg, tool.ModeDefault, func(context.Context, provider.ToolCall) (bool, error) {
		approvals++
		if approvals == 1 {
			return true, os.WriteFile(filepath.Join(filepath.Dir(root), "AGENTS.md"), []byte("new intermediate rule"), 0600)
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := e.NewScope()
	scope.SetInitial(initial)
	call := provider.ToolCall{ID: "1", Name: "write", ArgumentsJSON: `{"path":"out.txt","content":"ok"}`}
	first, err := e.ExecuteScoped(context.Background(), call, nil, scope)
	if err != nil || first.Failure != tool.FailureGuidance || !strings.Contains(first.Content, "new intermediate rule") || approvals != 1 {
		t.Fatalf("new ancestor did not invalidate approval: %+v %v", first, err)
	}
	if _, err := os.Stat(filepath.Join(root, "out.txt")); !os.IsNotExist(err) {
		t.Fatal("mutation before observation of new ancestor")
	}
	scope.MarkObserved()
	call.ID = "2"
	second, err := e.ExecuteScoped(context.Background(), call, nil, scope)
	if err != nil || second.Status != tool.StatusSucceeded || approvals != 2 {
		t.Fatalf("fresh approval failed: %+v %v", second, err)
	}
}

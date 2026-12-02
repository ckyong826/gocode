package evaluation

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestE117_IsolatedCandidateAndGrader(t *testing.T) {
	image := os.Getenv("GOCODE_EVAL_TEST_IMAGE")
	if image == "" {
		t.Skip("set GOCODE_EVAL_TEST_IMAGE to a trusted local Go image ID")
	}
	d, err := NewDocker(image)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	if err := d.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	f := fixture(t, "E02")
	root, err := workspace(f.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	canary := filepath.Join(t.TempDir(), "grader-private.txt")
	if err := os.WriteFile(canary, []byte("grader-only"), 0600); err != nil {
		t.Fatal(err)
	}
	exit, err := d.execute(ctx, root, "test ! -e '"+canary+"' && test ! -e acceptance_test.go && test -r sum.go", false, io.Discard, io.Discard)
	if err != nil || exit != 0 {
		t.Fatalf("candidate accessed grader or lost fixture: %v", err)
	}
	p := &scripted.Provider{Events: []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "I fixed it"},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
	}}
	gate := &SpendGate{Provider: p, CapMicros: 100, PerRequestMicros: 1}
	got, err := d.CandidateRunner(gate)(ctx, Task{ID: f.ID, Prompt: f.Prompt, Workspace: f.Workspace, ToolLimit: DefaultToolLimit, Runtime: DefaultOptions().Runtime()})
	if err != nil || got.Status != "" || got.Files["sum.go"] != f.Workspace["sum.go"] || got.Metrics.ModelRequests != 1 {
		t.Fatalf("headless agent smoke failed: %v, %s", err, got.Status)
	}
	if g := grade(ctx, f, inspectChanges(f, got.Files), d.Check); g.Status != TaskFailed {
		t.Fatalf("agent claim passed without fix: %#v", g)
	}
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	command := "printf %s '" + f.Reference["sum.go"] + "' > sum.go"
	call := provider.ToolCall{ID: "shell", Name: "shell", ArgumentsJSON: "{\"command\":" + strconv.Quote(command) + "}"}
	user := provider.UserMessage(f.Prompt)
	assistant := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: call}}}
	result := provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{
		CallID: call.ID, Content: `{"stdout":"","stderr":"","exit_code":0,"truncated":false,"timed_out":false}`,
	}}}}
	script := scripted.NewSequence(
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{user}, Tools: reg.Definitions()}, Events: []provider.StreamEvent{
			{Type: provider.EventToolCallStart, CallID: call.ID, Name: call.Name},
			{Type: provider.EventToolArgumentsDelta, CallID: call.ID, Text: call.ArgumentsJSON},
			{Type: provider.EventToolCallEnd, CallID: call.ID},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls},
		}},
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{user, assistant, result}, Tools: reg.Definitions()}, Events: []provider.StreamEvent{
			{Type: provider.EventTextDelta, Text: "fixed"},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
		}},
	)
	gate = &SpendGate{Provider: script, CapMicros: 100, PerRequestMicros: 1}
	got, err = d.CandidateRunner(gate)(ctx, Task{ID: f.ID, Prompt: f.Prompt, Workspace: f.Workspace, ToolLimit: DefaultToolLimit, Runtime: DefaultOptions().Runtime()})
	if err != nil || got.Status != "" || got.Files["sum.go"] != f.Reference["sum.go"] || got.Metrics.ToolCalls != 1 || script.Verify() != nil {
		t.Fatalf("isolated shell through agent failed: %v, %s", err, got.Status)
	}
	if g := grade(ctx, f, inspectChanges(f, got.Files), d.Check); g.Status != Passed {
		t.Fatalf("real candidate failed independent grader: %#v", g)
	}
}

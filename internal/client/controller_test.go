package client

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/tool"
)

func writeSequence(t *testing.T, root string, approved bool) *scripted.Sequence {
	t.Helper()
	c := provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
	content := "permission denied"
	if approved {
		content = "file written"
	}
	return singleToolSequence(t, root, c, content, !approved)
}

func singleToolSequence(t *testing.T, root string, c provider.ToolCall, content string, isError bool) *scripted.Sequence {
	t.Helper()
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	u := provider.UserMessage(c.Name)
	assistant := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: c}}}
	result := provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: c.ID, Content: content, IsError: isError}}}}
	return scripted.NewSequence(
		toolCallTurn(c, reg.Definitions()),
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{u, assistant, result}, Tools: reg.Definitions()}, Events: []provider.StreamEvent{
			{Type: provider.EventTextDelta, Text: "done"},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
		}},
	)
}

func nextClientEvent(t *testing.T, run *runHandle) (clientEvent, bool) {
	t.Helper()
	select {
	case e, ok := <-run.events:
		return e, ok
	case <-time.After(5 * time.Second):
		run.Cancel()
		t.Fatal("client event delivery timed out")
		return clientEvent{}, false
	}
}

func waitClientRun(t *testing.T, run *runHandle) runResult {
	t.Helper()
	select {
	case <-run.done:
		return run.Wait()
	case <-time.After(5 * time.Second):
		run.Cancel()
		t.Fatal("client worker did not finish")
		return runResult{}
	}
}

func TestC008_AsyncApprovalAndStreaming(t *testing.T) {
	for _, approve := range []bool{true, false} {
		root := t.TempDir()
		path := filepath.Join(root, "a.txt")
		if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		p := writeSequence(t, root, approve)
		run, err := startRun(context.Background(), config{cwd: root, prompt: "write", mode: tool.ModeDefault}, p, true)
		if err != nil {
			t.Fatal(err)
		}
		defer run.Cancel()
		var output strings.Builder
		var request *approvalRequest
		var sawTool bool
		for {
			e, ok := nextClientEvent(t, run)
			if !ok {
				break
			}
			if e.approval != nil {
				request = e.approval
				if !sawTool || request.Call.ID != "w" || request.Call.Name != "write" {
					t.Fatal("approval not correlated with requested tool")
				}
				if data, _ := os.ReadFile(path); string(data) != "old" {
					t.Fatal("write happened before approval")
				}
				if !request.Respond(approve) || request.Respond(!approve) {
					t.Fatal("approval must accept exactly one response")
				}
			} else {
				switch e.agent.Type {
				case agent.ToolRequested:
					sawTool = true
				case agent.TextDelta:
					output.WriteString(e.agent.Text)
				}
			}
		}
		result := waitClientRun(t, run)
		if result.Err != nil || result.Status != agent.RunCompleted || p.Verify() != nil || output.String() != "done" || request == nil {
			t.Fatalf("result=%#v script=%v text=%q", result, p.Verify(), output.String())
		}
		want := "old"
		if approve {
			want = "new"
		}
		if data, _ := os.ReadFile(path); string(data) != want {
			t.Fatalf("approval=%v file=%q", approve, data)
		}
		if request.Respond(true) {
			t.Fatal("stale response accepted")
		}
	}
}

func TestC009_CancelWhileAwaitingApproval(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.txt")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	p := writeSequence(t, root, false)
	run, err := startRun(context.Background(), config{cwd: root, prompt: "write", mode: tool.ModeDefault}, p, true)
	if err != nil {
		t.Fatal(err)
	}
	defer run.Cancel()
	for {
		e, ok := nextClientEvent(t, run)
		if !ok {
			t.Fatal("run ended without requesting approval")
		}
		if e.approval == nil {
			continue
		}
		run.Cancel()
		result := waitClientRun(t, run)
		if !errors.Is(result.Err, context.Canceled) || result.Status != agent.RunCancelled || e.approval.Respond(true) {
			t.Fatalf("unexpected cancellation: %#v", result)
		}
		if data, _ := os.ReadFile(path); string(data) != "old" {
			t.Fatal("cancelled approval mutated workspace")
		}
		return
	}
}

func TestC010_CancelWithFullEventQueue(t *testing.T) {
	events := make([]provider.StreamEvent, 1000)
	for i := range events {
		events[i] = provider.StreamEvent{Type: provider.EventTextDelta, Text: "x"}
	}
	events = append(events, provider.StreamEvent{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop})
	p := &scripted.Provider{Events: events}
	run, err := startRun(context.Background(), config{cwd: t.TempDir(), prompt: "x", mode: tool.ModeDefault}, p, true)
	if err != nil {
		t.Fatal(err)
	}
	defer run.Cancel()
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for len(run.events) < cap(run.events) {
		select {
		case <-deadline:
			t.Fatal("event queue never filled")
		case <-run.done:
			t.Fatal("worker finished despite backpressure")
		case <-tick.C:
		}
	}
	run.Cancel()
	result := waitClientRun(t, run)
	if !errors.Is(result.Err, context.Canceled) || result.Status != agent.RunCancelled {
		t.Fatalf("terminal result lost: %#v", result)
	}
	for range run.events {
	}
	if again := run.Wait(); again.Status != result.Status || !errors.Is(again.Err, context.Canceled) {
		t.Fatal("terminal result not stable")
	}
}

func TestC011_ProviderFailureHasTerminalResult(t *testing.T) {
	cause := errors.New("provider failed")
	p := &scripted.Provider{OpenErr: cause}
	run, err := startRun(context.Background(), config{cwd: t.TempDir(), prompt: "x", mode: tool.ModeDefault}, p, false)
	if err != nil {
		t.Fatal(err)
	}
	defer run.Cancel()
	for {
		if _, ok := nextClientEvent(t, run); !ok {
			break
		}
	}
	result := waitClientRun(t, run)
	if result.Status != agent.RunFailed || !errors.Is(result.Err, cause) {
		t.Fatalf("terminal result=%#v", result)
	}
}

func TestC022_RuntimeLimitReleasesFullQueue(t *testing.T) {
	events := make([]provider.StreamEvent, 1000)
	for i := range events {
		events[i] = provider.StreamEvent{Type: provider.EventTextDelta, Text: "x"}
	}
	run, err := startRunWithLimits(context.Background(), config{cwd: t.TempDir(), prompt: "x", mode: tool.ModeReadOnly}, &scripted.Provider{Events: events}, true, agent.Limits{MaxRuntime: 250 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Cancel()
	result := waitClientRun(t, run)
	if !errors.Is(result.Err, agent.ErrRunLimit) || result.Status != agent.RunLimitReached {
		t.Fatalf("runtime limit lost: %#v", result)
	}
	if len(run.events) != cap(run.events) {
		t.Fatal("test did not reach full queue")
	}
}

func toolCallTurn(c provider.ToolCall, tools []provider.ToolDefinition) scripted.Turn {
	return scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage(c.Name)}, Tools: tools}, Events: []provider.StreamEvent{
		{Type: provider.EventToolCallStart, CallID: c.ID, Name: c.Name},
		{Type: provider.EventToolArgumentsDelta, CallID: c.ID, Text: c.ArgumentsJSON},
		{Type: provider.EventToolCallEnd, CallID: c.ID},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls},
	}}
}

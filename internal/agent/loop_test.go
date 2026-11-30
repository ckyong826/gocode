package agent_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/testutil"
	"github.com/ckyong826/gocode/internal/tool"
)

func assistantCall(c provider.ToolCall) provider.Message {
	return provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: c}}}
}

func resultMessage(id, text string, failed bool) provider.Message {
	return provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: id, Content: text, IsError: failed}}}}
}

func callEvents(c provider.ToolCall) []provider.StreamEvent {
	return []provider.StreamEvent{
		{Type: provider.EventToolCallStart, CallID: c.ID, Name: c.Name},
		{Type: provider.EventToolArgumentsDelta, CallID: c.ID, Text: c.ArgumentsJSON},
		{Type: provider.EventToolCallEnd, CallID: c.ID},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls},
	}
}

func nativeLoopExecutor(t *testing.T, root string, mode tool.Mode, approve tool.Approver) *tool.Executor {
	t.Helper()
	r, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(r, mode, approve)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestL001_RealFileMultiTurn(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
	approved := 0
	e := nativeLoopExecutor(t, root, tool.ModeDefault, func(context.Context, provider.ToolCall) (bool, error) {
		approved++
		return true, nil
	})
	user := provider.UserMessage("Fix a.txt")
	read := provider.ToolCall{ID: "r", Name: "read", ArgumentsJSON: `{"path":"a.txt"}`}
	edit := provider.ToolCall{ID: "e", Name: "edit", ArgumentsJSON: `{"path":"a.txt","old_text":"old","new_text":"new"}`}
	verify := provider.ToolCall{ID: "v", Name: "read", ArgumentsJSON: `{"path":"a.txt"}`}
	messages := []provider.Message{user}
	request := func() provider.CompletionRequest {
		return provider.CompletionRequest{Messages: append([]provider.Message(nil), messages...), Tools: e.Definitions()}
	}
	turns := []scripted.Turn{{Want: request(), Events: callEvents(read)}}
	messages = append(messages, assistantCall(read), resultMessage("r", "old", false))
	turns = append(turns, scripted.Turn{Want: request(), Events: callEvents(edit)})
	messages = append(messages, assistantCall(edit), resultMessage("e", "file edited", false))
	turns = append(turns, scripted.Turn{Want: request(), Events: callEvents(verify)})
	messages = append(messages, assistantCall(verify), resultMessage("v", "new", false))
	turns = append(turns, scripted.Turn{Want: request(), Events: []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "Fixed"},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
	}})
	p := scripted.NewSequence(turns...)
	a, err := agent.NewWithTools(p, e, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	var requested, completed int
	err = a.Run(context.Background(), "Fix a.txt", func(event agent.AgentEvent) {
		switch event.Type {
		case agent.ToolRequested:
			requested++
		case agent.ToolCompleted:
			completed++
		}
	})
	if err != nil || p.Verify() != nil || approved != 1 || requested != 3 || completed != 3 {
		t.Fatalf("error=%v script=%v approved=%d requested=%d completed=%d", err, p.Verify(), approved, requested, completed)
	}
	if got, err := os.ReadFile(filepath.Join(root, "a.txt")); err != nil || string(got) != "new" {
		t.Fatalf("file=%q error=%v", got, err)
	}
}

func TestL002_DeniedToolResult(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
	e := nativeLoopExecutor(t, root, tool.ModeDefault, nil)
	c := provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
	u := provider.UserMessage("Write")
	p := scripted.NewSequence(
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{u}, Tools: e.Definitions()}, Events: callEvents(c)},
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{u, assistantCall(c), resultMessage("w", "permission denied: approval required", true)}, Tools: e.Definitions()}, Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}},
	)
	a, err := agent.NewWithTools(p, e, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(context.Background(), "Write", nil); err != nil || p.Verify() != nil {
		t.Fatalf("error=%v script=%v", err, p.Verify())
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(got) != "old" {
		t.Fatal("denied operation changed a file")
	}
}

func TestL003_BudgetPreventsSideEffects(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
	e := nativeLoopExecutor(t, root, tool.ModeFullAccess, nil)
	c := provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
	p := scripted.NewSequence(scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("Write")}, Tools: e.Definitions()}, Events: callEvents(c)})
	a, err := agent.NewWithTools(p, e, agent.Limits{MaxModelTurns: 1})
	if err != nil {
		t.Fatal(err)
	}
	var terminal agent.EventType
	err = a.Run(context.Background(), "Write", func(event agent.AgentEvent) { terminal = event.Type })
	if !errors.Is(err, agent.ErrRunLimit) || terminal != agent.RunLimitReached || p.Verify() != nil {
		t.Fatalf("error=%v terminal=%s script=%v", err, terminal, p.Verify())
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(got) != "old" {
		t.Fatal("last-turn tool call must not execute without room for result")
	}
}

func TestL004_IncompleteCallNeverExecutes(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
	e := nativeLoopExecutor(t, root, tool.ModeFullAccess, nil)
	c := provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
	events := callEvents(c)
	p := &scripted.Provider{Events: events[:len(events)-1]}
	a, err := agent.NewWithTools(p, e, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(context.Background(), "Write", nil); !errors.Is(err, agent.ErrIncompleteResponse) {
		t.Fatalf("error=%v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(got) != "old" {
		t.Fatal("incomplete operation changed file")
	}
}

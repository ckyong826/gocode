package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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

func TestL005_ShellFailureRepairAndVerify(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "old", "unrelated.txt": "unchanged"})
	approvals := 0
	e := nativeLoopExecutor(t, root, tool.ModeDefault, func(context.Context, provider.ToolCall) (bool, error) {
		approvals++
		return true, nil
	})
	command := `printf check; if [ "$(cat a.txt)" = new ]; then exit 0; else exit 7; fi`
	if runtime.GOOS == "windows" {
		command = `[Console]::Write('check'); if ((Get-Content -Raw a.txt) -ne 'new') { exit 7 }; exit 0`
	}
	// Build the exact JSON expected from the provider independently of shell output.
	arguments, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	first := provider.ToolCall{ID: "first", Name: "shell", ArgumentsJSON: string(arguments)}
	edit := provider.ToolCall{ID: "edit", Name: "edit", ArgumentsJSON: `{"path":"a.txt","old_text":"old","new_text":"new"}`}
	last := provider.ToolCall{ID: "last", Name: "shell", ArgumentsJSON: string(arguments)}
	u := provider.UserMessage("Make check pass")
	messages := []provider.Message{u}
	request := func() provider.CompletionRequest {
		return provider.CompletionRequest{Messages: append([]provider.Message(nil), messages...), Tools: e.Definitions()}
	}
	turns := []scripted.Turn{{Want: request(), Events: callEvents(first)}}
	messages = append(messages, assistantCall(first), resultMessage(first.ID, `{"stdout":"check","stderr":"","exit_code":7,"truncated":false,"timed_out":false,"failure":"nonzero_exit"}`, true))
	turns = append(turns, scripted.Turn{Want: request(), Events: callEvents(edit)})
	messages = append(messages, assistantCall(edit), resultMessage(edit.ID, "file edited", false))
	turns = append(turns, scripted.Turn{Want: request(), Events: callEvents(last)})
	messages = append(messages, assistantCall(last), resultMessage(last.ID, `{"stdout":"check","stderr":"","exit_code":0,"truncated":false,"timed_out":false}`, false))
	turns = append(turns, scripted.Turn{Want: request(), Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}})
	p := scripted.NewSequence(turns...)
	a, err := agent.NewWithTools(p, e, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(context.Background(), "Make check pass", nil); err != nil || p.Verify() != nil || approvals != 3 {
		t.Fatalf("error=%v script=%v", err, p.Verify())
	}
	if got, err := os.ReadFile(filepath.Join(root, "a.txt")); err != nil || string(got) != "new" {
		t.Fatalf("file=%q error=%v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "unrelated.txt")); err != nil || string(got) != "unchanged" {
		t.Fatal("unrelated file changed")
	}
}

func TestL006_BatchOverBudget(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
	e := nativeLoopExecutor(t, root, tool.ModeFullAccess, nil)
	aCall := provider.ToolCall{ID: "a", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
	bCall := provider.ToolCall{ID: "b", Name: "write", ArgumentsJSON: `{"path":"b.txt","content":"new"}`}
	events := append([]provider.StreamEvent(nil), callEvents(aCall)[:3]...)
	events = append(events, callEvents(bCall)...)
	p := &scripted.Provider{Events: events}
	a, err := agent.NewWithTools(p, e, agent.Limits{MaxToolCalls: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(context.Background(), "Write both", nil); !errors.Is(err, agent.ErrRunLimit) {
		t.Fatalf("error=%v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(got) != "old" {
		t.Fatal("over-budget batch must not partially execute")
	}
	if _, err := os.Stat(filepath.Join(root, "b.txt")); !os.IsNotExist(err) {
		t.Fatal("over-budget batch must not create a file")
	}
}

func TestL007_ResponseSizeLimit(t *testing.T) {
	p := &scripted.Provider{Events: []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: strings.Repeat("x", 4<<20)},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
	}}
	var terminal agent.EventType
	err := agent.New(p).Run(context.Background(), "prompt", func(event agent.AgentEvent) { terminal = event.Type })
	if !errors.Is(err, agent.ErrRunLimit) || terminal != agent.RunLimitReached {
		t.Fatalf("error=%v terminal=%s", err, terminal)
	}
}

func TestL008_InvalidToolRecovery(t *testing.T) {
	for _, tc := range []struct {
		name    string
		call    provider.ToolCall
		message string
		failure tool.Failure
	}{
		{"unknown", provider.ToolCall{ID: "x", Name: "missing", ArgumentsJSON: "{}"}, "unknown tool", tool.FailureUnknownTool},
		{"arguments", provider.ToolCall{ID: "x", Name: "write", ArgumentsJSON: `{"path":"a.txt"}`}, "invalid tool arguments: content must be a string", tool.FailureArguments},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
			e := nativeLoopExecutor(t, root, tool.ModeFullAccess, nil)
			u := provider.UserMessage("fix")
			p := scripted.NewSequence(
				scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{u}, Tools: e.Definitions()}, Events: callEvents(tc.call)},
				scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{u, assistantCall(tc.call), resultMessage("x", tc.message, true)}, Tools: e.Definitions()}, Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}},
			)
			a, err := agent.NewWithTools(p, e, agent.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			var result tool.Outcome
			err = a.Run(context.Background(), "fix", func(event agent.AgentEvent) {
				if event.Type == agent.ToolCompleted {
					result = event.Result
				}
			})
			if err != nil || p.Verify() != nil || result.Failure != tc.failure {
				t.Fatalf("recovery: %v %v %+v", err, p.Verify(), result)
			}
			if got, err := os.ReadFile(filepath.Join(root, "a.txt")); err != nil || string(got) != "old" {
				t.Fatal("invalid call changed file")
			}
		})
	}
}

func TestL010_CancelToolBatch(t *testing.T) {
	root := testutil.Workspace(t, nil)
	e := nativeLoopExecutor(t, root, tool.ModeFullAccess, nil)
	first := provider.ToolCall{ID: "a", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"a"}`}
	second := provider.ToolCall{ID: "b", Name: "write", ArgumentsJSON: `{"path":"b.txt","content":"b"}`}
	events := append(callEvents(first)[:3], callEvents(second)...)
	a, err := agent.NewWithTools(&scripted.Provider{Events: events}, e, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requests := 0
	err = a.Run(ctx, "write both", func(event agent.AgentEvent) {
		if event.Type == agent.ToolRequested {
			requests++
		}
		if event.Type == agent.ToolCompleted {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || requests != 1 {
		t.Fatalf("cancellation: %v requests=%d", err, requests)
	}
	if _, err := os.Stat(filepath.Join(root, "b.txt")); !os.IsNotExist(err) {
		t.Fatal("second operation executed after cancellation")
	}
}

func TestL011_DuplicateCallAcrossTurns(t *testing.T) {
	root := testutil.Workspace(t, nil)
	e := nativeLoopExecutor(t, root, tool.ModeFullAccess, nil)
	c := provider.ToolCall{ID: "same", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"first"}`}
	second := c
	second.ArgumentsJSON = `{"path":"a.txt","content":"second"}`
	u := provider.UserMessage("write")
	p := scripted.NewSequence(
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{u}, Tools: e.Definitions()}, Events: callEvents(c)},
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{u, assistantCall(c), resultMessage(c.ID, "file written", false)}, Tools: e.Definitions()}, Events: callEvents(second)},
	)
	a, err := agent.NewWithTools(p, e, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(context.Background(), "write", nil); !errors.Is(err, agent.ErrInvalidEvent) || p.Verify() != nil {
		t.Fatalf("duplicate call: %v %v", err, p.Verify())
	}
	if got, err := os.ReadFile(filepath.Join(root, "a.txt")); err != nil || string(got) != "first" {
		t.Fatal("duplicate call executed")
	}
}

func TestL012_CloseFailurePreventsExecution(t *testing.T) {
	root := testutil.Workspace(t, nil)
	e := nativeLoopExecutor(t, root, tool.ModeFullAccess, nil)
	c := provider.ToolCall{ID: "x", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
	cause := errors.New("close failed")
	p := &trackingProvider{inner: &scripted.Provider{Events: callEvents(c)}, closeErr: cause}
	a, err := agent.NewWithTools(p, e, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(context.Background(), "write", nil); !errors.Is(err, cause) {
		t.Fatalf("cleanup error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("tool executed after stream cleanup failure")
	}
}

type deadlineProvider struct{}

func (deadlineProvider) Stream(ctx context.Context, _ provider.CompletionRequest) (provider.Stream, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestL013_RuntimeBudget(t *testing.T) {
	e := nativeLoopExecutor(t, testutil.Workspace(t, nil), tool.ModeReadOnly, nil)
	a, err := agent.NewWithTools(deadlineProvider{}, e, agent.Limits{MaxRuntime: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	var terminal agent.EventType
	err = a.Run(context.Background(), "wait", func(event agent.AgentEvent) { terminal = event.Type })
	if !errors.Is(err, agent.ErrRunLimit) || terminal != agent.RunLimitReached {
		t.Fatalf("runtime budget: %v %s", err, terminal)
	}
}

type barrierReadTool struct {
	name    string
	entered chan struct{}
	release chan struct{}
}

func (b *barrierReadTool) Capability() tool.Capability { return tool.CapabilityRead }
func (b *barrierReadTool) Definition() provider.ToolDefinition {
	return provider.ToolDefinition{
		Name:           b.name,
		Description:    "Barrier test read tool",
		ParametersJSON: `{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`,
	}
}
func (b *barrierReadTool) Prepare(args tool.Arguments) (tool.Operation, error) {
	id, err := args.RequiredString("id")
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (tool.Outcome, error) {
		b.entered <- struct{}{}
		select {
		case <-b.release:
		case <-ctx.Done():
			return tool.Outcome{}, ctx.Err()
		}
		return tool.Outcome{Status: tool.StatusSucceeded, Content: "result-" + id}, nil
	}, nil
}

func TestParallelReadOnlyToolBatchPreservesOrder(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	reg, err := tool.NewRegistry(&barrierReadTool{name: "barrier_read", entered: entered, release: release})
	if err != nil {
		t.Fatal(err)
	}
	exec, err := tool.NewExecutor(reg, tool.ModeDefault, nil)
	if err != nil {
		t.Fatal(err)
	}
	c1 := provider.ToolCall{ID: "c1", Name: "barrier_read", ArgumentsJSON: `{"id":"first"}`}
	c2 := provider.ToolCall{ID: "c2", Name: "barrier_read", ArgumentsJSON: `{"id":"second"}`}

	var evs []provider.StreamEvent
	for _, c := range []provider.ToolCall{c1, c2} {
		evs = append(evs,
			provider.StreamEvent{Type: provider.EventToolCallStart, CallID: c.ID, Name: c.Name},
			provider.StreamEvent{Type: provider.EventToolArgumentsDelta, CallID: c.ID, Text: c.ArgumentsJSON},
			provider.StreamEvent{Type: provider.EventToolCallEnd, CallID: c.ID},
		)
	}
	evs = append(evs, provider.StreamEvent{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls})

	u := provider.UserMessage("read both")
	p := scripted.NewSequence(
		scripted.Turn{
			Want:   provider.CompletionRequest{Messages: []provider.Message{u}, Tools: exec.Definitions()},
			Events: evs,
		},
		scripted.Turn{
			Want: provider.CompletionRequest{
				Messages: []provider.Message{
					u,
					{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
						{Kind: provider.ContentToolCall, Call: c1},
						{Kind: provider.ContentToolCall, Call: c2},
					}},
					resultMessage("c1", "result-first", false),
					resultMessage("c2", "result-second", false),
				},
				Tools: exec.Definitions(),
			},
			Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}},
		},
	)
	a, err := agent.NewWithTools(p, exec, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		// If tools ran sequentially, the second entered signal would never arrive before release.
		<-entered
		<-entered
		close(release)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := a.Run(ctx, "read both", nil); err != nil || p.Verify() != nil {
		t.Fatalf("parallel batch failed: err=%v verify=%v", err, p.Verify())
	}
}

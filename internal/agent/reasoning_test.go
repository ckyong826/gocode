package agent_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/testutil"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestH004_ReasoningSurvivesToolLoopAndContinuation(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "hello"})
	e := nativeLoopExecutor(t, root, tool.ModeReadOnly, nil)
	u := provider.UserMessage("read")
	call := provider.ToolCall{ID: "read-1", Name: "read", ArgumentsJSON: `{"path":"a.txt"}`}
	assistant := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
		{Kind: provider.ContentReasoning, Text: "first reasoning"},
		{Kind: provider.ContentToolCall, Call: call},
	}}
	result := provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: call.ID, Content: "hello"}}}}
	final := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
		{Kind: provider.ContentReasoning, Text: "final reasoning"},
		{Kind: provider.ContentText, Text: "answer"},
	}}
	history := []provider.Message{u, assistant, result, final}
	events := append([]provider.StreamEvent{{Type: provider.EventReasoningDelta, Text: "first "}, {Type: provider.EventReasoningDelta, Text: "reasoning"}}, callEvents(call)...)
	p := scripted.NewSequence(
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{u}, Tools: e.Definitions()}, Events: events},
		scripted.Turn{Want: provider.CompletionRequest{Messages: history[:3], Tools: e.Definitions()}, Events: []provider.StreamEvent{
			{Type: provider.EventReasoningDelta, Text: "final reasoning"},
			{Type: provider.EventTextDelta, Text: "answer"},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
		}},
		scripted.Turn{Want: provider.CompletionRequest{Messages: append(append([]provider.Message(nil), history...), provider.UserMessage("continue")), Tools: e.Definitions()}, Events: []provider.StreamEvent{
			{Type: provider.EventTextDelta, Text: "continued"},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
		}},
	)
	a, err := agent.NewWithTools(p, e, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	var reason, text string
	got, err := a.RunConversation(context.Background(), agent.ConversationInput{Prompt: "read"}, func(e agent.AgentEvent) {
		if e.Type == agent.ReasoningDelta {
			reason += e.Text
		} else if e.Type == agent.TextDelta {
			text += e.Text
		}
	})
	if err != nil || !reflect.DeepEqual(got.Messages, history) || reason != "first reasoningfinal reasoning" || text != "answer" {
		t.Fatalf("reasoning lost: %v %v", got, err)
	}
	_, err = a.RunConversation(context.Background(), agent.ConversationInput{History: got.Messages, Prompt: "continue"}, nil)
	if err != nil || p.Verify() != nil {
		t.Fatalf("continuation: %v %v", err, p.Verify())
	}
}

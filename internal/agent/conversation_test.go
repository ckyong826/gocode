package agent_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
)

func TestH001_ConversationContinuation(t *testing.T) {
	history := []provider.Message{
		provider.UserMessage("first"),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: "answer"}}},
	}
	instructions := provider.Message{Role: provider.RoleSystem, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: "project rules"}}}
	p := scripted.NewSequence(scripted.Turn{
		Want: provider.CompletionRequest{Messages: append([]provider.Message{instructions}, append(append([]provider.Message(nil), history...), provider.UserMessage("next"))...)},
		Events: []provider.StreamEvent{
			{Type: provider.EventTextDelta, Text: "second"},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop, Usage: provider.Usage{Known: true, InputTokens: 10, OutputTokens: 2}},
		},
	})
	var usage provider.Usage
	got, err := agent.New(p).RunConversation(context.Background(), agent.ConversationInput{History: history, Instructions: "project rules", Prompt: "next"}, func(e agent.AgentEvent) {
		if e.Type == agent.ModelUsage {
			usage = e.Usage
		}
	})
	if err != nil || p.Verify() != nil || len(got.Messages) != 4 || !reflect.DeepEqual(got.Messages[:2], history) ||
		got.Messages[3].Content[0].Text != "second" || !usage.Known || got.ContextBytes <= 0 {
		t.Fatalf("conversation failed: %#v %v %v", got, err, p.Verify())
	}
	if len(history) != 2 {
		t.Fatal("history was mutated")
	}
}

func TestH002_InvalidHistoryAndBudget(t *testing.T) {
	p := &scripted.Provider{OpenErr: errors.New("must not call provider")}
	a := agent.New(p)
	for _, input := range []agent.ConversationInput{
		{Prompt: "x", History: []provider.Message{provider.UserMessage("unfinished")}},
		{Prompt: "x", MaxContextBytes: 1},
	} {
		result, err := a.RunConversation(context.Background(), input, nil)
		if err == nil || len(result.Messages) != 0 || errors.Is(err, p.OpenErr) {
			t.Fatalf("invalid input reached provider: %#v %v", result, err)
		}
	}
}

func TestH003_HistoricalToolPairsAreNeverReplayed(t *testing.T) {
	c := provider.ToolCall{ID: "old", Name: "shell", ArgumentsJSON: `{"command":"never replay"}`}
	history := []provider.Message{
		provider.UserMessage("first"),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: c}}},
		{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: c.ID, Content: "done"}}}},
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: "finished"}}},
	}
	p := scripted.NewSequence(scripted.Turn{
		Want:   provider.CompletionRequest{Messages: append(append([]provider.Message(nil), history...), provider.UserMessage("next"))},
		Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}},
	})
	result, err := agent.New(p).RunConversation(context.Background(), agent.ConversationInput{History: history, Prompt: "next"}, nil)
	if err != nil || p.Verify() != nil || len(result.Messages) != 6 {
		t.Fatalf("history replay or continuation failure: %v %v", err, p.Verify())
	}
	if protocol.ValidateHistory(history[:2]) == nil {
		t.Fatal("unmatched historical tool call accepted")
	}
}

func TestH005_ContextMeasurementAndLimitReason(t *testing.T) {
	p := scripted.NewSequence(scripted.Turn{
		Want: provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("hello")}},
		Events: []provider.StreamEvent{
			{Type: provider.EventTextDelta, Text: "a longer answer"},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
		},
	})
	a := agent.New(p)
	input := agent.ConversationInput{Prompt: "hello"}
	before, err := a.MeasureConversation(input)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.RunConversation(context.Background(), input, nil)
	if err != nil {
		t.Fatal(err)
	}
	after, err := a.MeasureConversation(agent.ConversationInput{History: got.Messages})
	if err != nil || after != got.ContextBytes || after <= before || p.Verify() != nil {
		t.Fatalf("context measurement mismatch: before=%d after=%d result=%d err=%v", before, after, got.ContextBytes, err)
	}
	input.MaxContextBytes = 1
	_, err = a.RunConversation(context.Background(), input, nil)
	var limit *agent.LimitError
	if !errors.Is(err, agent.ErrRunLimit) || !errors.As(err, &limit) || limit.Reason != agent.LimitContextBytes || limit.Used != before || limit.Limit != 1 {
		t.Fatalf("incorrect context limit error: %v", err)
	}
}

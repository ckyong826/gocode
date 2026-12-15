package contextengine_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
)

func TestBudget(t *testing.T) {
	b, err := contextengine.NewBudget(provider.Capabilities{Window: 128000, Generation: 16000}, 200000, 0)
	if err != nil || b.Hard != 112000 || b.Drain != 56000 || b.Pressure != 78400 || b.Critical != 95200 {
		t.Fatalf("budget=%+v err=%v", b, err)
	}
	for _, c := range []provider.Capabilities{
		{Window: 100, Generation: 100},
		{Output: 1, Generation: 2},
		{Input: -1},
	} {
		if _, err := contextengine.NewBudget(c, 1000, 0); err == nil {
			t.Fatalf("invalid capabilities accepted: %+v", c)
		}
	}
}

func TestLogicalTurnAndAdmission(t *testing.T) {
	ctx := context.Background()
	p := &scripted.Provider{}
	e, err := contextengine.New(contextengine.Input{Prompt: "inspect"}, p)
	if err != nil {
		t.Fatal(err)
	}
	first, err := e.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := e.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	call := provider.ToolCall{ID: "c", Name: "read", ArgumentsJSON: "{}"}
	message := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: call}}}
	if err := e.AppendAssistant(message, provider.FinishToolCalls); err == nil {
		t.Fatal("accepted a response before dispatch")
	}
	stream, err := first.Send(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.AppendAssistant(provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: call}}}, provider.FinishToolCalls); err != nil {
		t.Fatal(err)
	}
	if _, err := duplicate.Send(ctx); err == nil {
		t.Fatal("stale request dispatched")
	}
	if _, err := e.Prepare(ctx); err == nil {
		t.Fatal("unresolved call group admitted")
	}
	if err := e.AppendAssistant(provider.UserMessage("synthetic"), provider.FinishStop); err == nil {
		t.Fatal("synthetic user advanced logical turn")
	}
	if err := e.AppendTool(provider.ToolResult{CallID: "wrong"}); err == nil {
		t.Fatal("unmatched result accepted")
	}
	if err := e.AppendTool(provider.ToolResult{CallID: "c", Content: "ok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Prepare(ctx); err != nil || e.Snapshot().LogicalTurn != 1 {
		t.Fatalf("valid continuation rejected: %v", err)
	}

}

func TestHardLimitInclusive(t *testing.T) {
	ctx := context.Background()
	p := scripted.NewSequence()
	input := contextengine.Input{Prompt: "inspect"}
	req := contextengine.Build(input, true)
	size, err := contextengine.Measure(req)
	if err != nil {
		t.Fatal(err)
	}
	input.TokenCap = size + 256
	e, err := contextengine.New(input, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	input.TokenCap--
	e, err = contextengine.New(input, p)
	if err != nil {
		t.Fatal(err)
	}
	var limit *contextengine.Limit
	if _, err := e.Prepare(ctx); !errors.As(err, &limit) || limit.Kind != "tokens" {
		t.Fatalf("expected local token rejection: %v", err)
	}
}

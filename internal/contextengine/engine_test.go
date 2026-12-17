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

type profileAdapter struct {
	scripted.Provider
	profile provider.Capabilities
}

func (p *profileAdapter) Capabilities() provider.Capabilities { return p.profile }

func TestZeroTokenCapUsesVerifiedModelProfile(t *testing.T) {
	for _, tc := range []struct {
		name      string
		profile   provider.Capabilities
		cap, hard int
	}{
		{"large window", provider.Capabilities{Window: 200000, Generation: 8000}, 0, 191744},
		{"million window", provider.Capabilities{Window: 1000000, Generation: 16000}, 0, 983744},
		{"input only", provider.Capabilities{Input: 300000}, 0, 299744},
		{"both limits", provider.Capabilities{Window: 1000000, Generation: 16000, Input: 220000}, 0, 219744},
		{"explicit cap", provider.Capabilities{Window: 1000000, Generation: 16000}, 64000, 63744},
		{"unknown", provider.Capabilities{}, 0, contextengine.UnknownModelInputTokens - 256},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := contextengine.New(contextengine.Input{Prompt: "test", TokenCap: tc.cap}, &profileAdapter{profile: tc.profile})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.Prepare(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := e.Snapshot().Budget.Hard; got != tc.hard {
				t.Fatalf("hard=%d want=%d", got, tc.hard)
			}
		})
	}
}

func TestOwnedAppendSizingParity(t *testing.T) {
	ctx := context.Background()
	input := contextengine.Input{
		Prompt: "inspect", Instructions: "root instructions",
		History: []provider.Message{provider.UserMessage("previous"), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: "answer"}}}},
		Tools:   []provider.ToolDefinition{{Name: "read", Description: "Read", ParametersJSON: "{}"}},
	}
	req := contextengine.Build(input, true)
	e, err := contextengine.New(input, &scripted.Provider{})
	if err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		want, err := contextengine.Measure(req)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			got, err := e.Bytes()
			if err != nil || got != want {
				t.Fatalf("got %d, want %d, err %v", got, want, err)
			}
		}
	}
	check()
	// Caller-owned history and tool definitions must not affect the projection.
	input.History[0].Content[0].Text = "mutated"
	input.Tools[0].Description = "mutated"
	check()
	dispatch := func() {
		t.Helper()
		p, err := e.Prepare(ctx)
		if err != nil {
			t.Fatal(err)
		}
		stream, err := p.Send(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Close(); err != nil {
			t.Fatal(err)
		}
	}
	dispatch()
	call := provider.ToolCall{ID: "c", Name: "read", ArgumentsJSON: "{}"}
	m := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: call}}}
	req.Messages = append(req.Messages, provider.Message{Role: m.Role, Content: []provider.ContentBlock{m.Content[0]}})
	if err := e.AppendAssistant(m, provider.FinishToolCalls); err != nil {
		t.Fatal(err)
	}
	m.Content[0].Call.Name = "mutated"
	check()
	r := provider.ToolResult{CallID: "c", Content: "quoted \"data\" and newline\n"}
	if err := e.AppendTool(r); err != nil {
		t.Fatal(err)
	}
	req.Messages = append(req.Messages, provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: r}}})
	check()
	dispatch()
	stop := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: "done"}}}
	if err := e.AppendAssistant(stop, provider.FinishStop); err != nil {
		t.Fatal(err)
	}
	req.Messages = append(req.Messages, stop)
	check()
	history, err := e.Completed()
	if err != nil {
		t.Fatal(err)
	}
	history[0].Content[0].Text = "changed"
	check()
}

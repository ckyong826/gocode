package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/session/journal"
	"github.com/ckyong826/gocode/internal/testutil"
)

type overflowOnceProvider struct {
	calls          int
	firstReqBytes  string
	secondReqBytes string
}

func (p *overflowOnceProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Window: 32768, Generation: 2048}
}

func (p *overflowOnceProvider) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	p.calls++
	raw, _ := json.Marshal(req)
	switch p.calls {
	case 1:
		p.firstReqBytes = string(raw)
		return nil, &provider.Failure{Kind: provider.FailureContext, Message: "provider context overflow"}
	case 2:
		// Mandatory L2 generic compaction call (tool-disabled!).
		if len(req.Tools) != 0 {
			return nil, errors.New("expected tool-disabled compaction request")
		}
		return (&scripted.Provider{Events: []provider.StreamEvent{
			{Type: provider.EventTextDelta, Text: "Compacted summary of prior conversation."},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop, Usage: provider.Usage{Known: true, InputTokens: 60, OutputTokens: 15}},
		}}).Stream(ctx, req)
	case 3:
		p.secondReqBytes = string(raw)
		if p.secondReqBytes == p.firstReqBytes {
			return nil, errors.New("resent unchanged overflowing request")
		}
		return (&scripted.Provider{Events: []provider.StreamEvent{
			{Type: provider.EventTextDelta, Text: "Completed after reduction."},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop, Usage: provider.Usage{Known: true, InputTokens: 90, OutputTokens: 10}},
		}}).Stream(ctx, req)
	default:
		return nil, errors.New("unexpected extra provider call")
	}
}

func TestAgentOverflowTriggersMandatoryReductionWithoutUnchangedResend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := journal.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()

	p := &overflowOnceProvider{}
	a := agent.New(p)
	hist := []provider.Message{
		provider.UserMessage("Initial task."),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("detailed verbose output ", 80)}}},
	}
	var reduced bool
	res, err := a.RunConversation(t.Context(), agent.ConversationInput{
		SessionID:    "s1",
		TaskID:       "t1",
		AgentID:      "a1",
		History:      hist,
		Prompt:       "Continue safely.",
		AgentJournal: j,
	}, func(e agent.AgentEvent) {
		if e.Type == agent.ContextReduced {
			reduced = true
		}
	})
	if err != nil {
		t.Fatalf("RunConversation failed: %v", err)
	}
	if !reduced || p.calls != 3 {
		t.Fatalf("expected overflow->compact->retry(reduced), reduced=%v calls=%d", reduced, p.calls)
	}
	if len(res.Messages) == 0 || res.Diagnostics.Stats.Completed < 1 {
		t.Fatalf("expected completed diagnostics, got %+v", res.Diagnostics)
	}
}

type funcProvider func(context.Context, provider.CompletionRequest) (provider.Stream, error)

func (f funcProvider) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	return f(ctx, req)
}

func TestAgentMixedCompactBatchRejectedAndExclusiveCompactSucceeds(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "hello"})
	executor := nativeLoopExecutor(t, root, "read-only", nil)
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := journal.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()

	var callCount int
	var sawMixedRejection, sawCompactReceipt bool
	p := funcProvider(func(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
		callCount++
		switch callCount {
		case 1:
			// Turn 1: model emits MIXED compact + read batch -> must reject both!
			return (&scripted.Provider{Events: []provider.StreamEvent{
				{Type: provider.EventToolCallStart, CallID: "c1", Name: contextengine.CompactToolName},
				{Type: provider.EventToolArgumentsDelta, CallID: "c1", Text: `{}`},
				{Type: provider.EventToolCallEnd, CallID: "c1"},
				{Type: provider.EventToolCallStart, CallID: "c2", Name: "read"},
				{Type: provider.EventToolArgumentsDelta, CallID: "c2", Text: `{"path":"a.txt"}`},
				{Type: provider.EventToolCallEnd, CallID: "c2"},
				{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls},
			}}).Stream(ctx, req)
		case 2:
			// Verify both c1 and c2 got correlated error results.
			var errCount int
			for _, m := range req.Messages {
				for _, b := range m.Content {
					if b.Kind == provider.ContentToolResult && b.Result.IsError && strings.Contains(b.Result.Content, "mixed compaction and tool batch rejected") {
						errCount++
					}
				}
			}
			if errCount == 2 {
				sawMixedRejection = true
			}
			// Turn 2: model emits VALID exclusive compact call!
			return (&scripted.Provider{Events: []provider.StreamEvent{
				{Type: provider.EventToolCallStart, CallID: "c3", Name: contextengine.CompactToolName},
				{Type: provider.EventToolArgumentsDelta, CallID: "c3", Text: `{"focus":"keep files"}`},
				{Type: provider.EventToolCallEnd, CallID: "c3"},
				{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls},
			}}).Stream(ctx, req)
		case 3:
			// L2 generic summarizer call (tools disabled).
			if len(req.Tools) != 0 {
				return nil, errors.New("expected tool-disabled summarizer call")
			}
			return (&scripted.Provider{Events: []provider.StreamEvent{
				{Type: provider.EventTextDelta, Text: "Summary preserving files."},
				{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
			}}).Stream(ctx, req)
		case 4:
			// Final turn after boundary compaction: verify receipt was recorded.
			for _, m := range req.Messages {
				for _, b := range m.Content {
					if b.Kind == provider.ContentToolResult && b.Result.CallID == "c3" && strings.Contains(b.Result.Content, "compaction scheduled") {
						sawCompactReceipt = true
					}
				}
			}
			return (&scripted.Provider{Events: []provider.StreamEvent{
				{Type: provider.EventTextDelta, Text: "All done."},
				{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
			}}).Stream(ctx, req)
		default:
			return nil, errors.New("unexpected extra call")
		}
	})

	a, err := agent.NewWithTools(p, executor, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	hist := []provider.Message{
		provider.UserMessage("Initial prompt."),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("verbose prior output ", 80)}}},
	}
	res, err := a.RunConversation(t.Context(), agent.ConversationInput{
		SessionID:    "s1",
		TaskID:       "t1",
		AgentID:      "a1",
		History:      hist,
		Prompt:       "Compact cleanly.",
		AgentJournal: j,
	}, nil)
	if err != nil {
		t.Fatalf("RunConversation failed: %v", err)
	}
	if !sawMixedRejection || !sawCompactReceipt {
		t.Fatalf("sawMixedRejection=%v sawCompactReceipt=%v", sawMixedRejection, sawCompactReceipt)
	}
	if res.Diagnostics.Stats.Scheduled < 1 || res.Diagnostics.Stats.Completed < 1 {
		t.Fatalf("expected durable compaction stats, got %+v", res.Diagnostics.Stats)
	}
}

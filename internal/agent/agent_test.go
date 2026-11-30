package agent_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
)

func TestA001_OrderedTextEvents(t *testing.T) {
	p := &scripted.Provider{Events: []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "Hello"},
		{Type: provider.EventTextDelta, Text: " "},
		{Type: provider.EventTextDelta, Text: "world"},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
	}}
	var got []agent.AgentEvent
	err := agent.New(p).Run(context.Background(), "Say hello", func(event agent.AgentEvent) {
		got = append(got, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []agent.AgentEvent{
		{Type: agent.RunStarted},
		{Type: agent.TextDelta, Text: "Hello"},
		{Type: agent.TextDelta, Text: " "},
		{Type: agent.TextDelta, Text: "world"},
		{Type: agent.RunCompleted},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %#v; want %#v", got, want)
	}
}

func TestA002_PromptForwarding(t *testing.T) {
	p := scripted.NewSequence(scripted.Turn{
		Want: provider.CompletionRequest{Messages: []provider.Message{{
			Role:    provider.RoleUser,
			Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: "Inspect the repository"}},
		}}},
		Events: []provider.StreamEvent{
			{Type: provider.EventTextDelta, Text: "ok"},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
		},
	})
	if err := agent.New(p).Run(context.Background(), "Inspect the repository", func(agent.AgentEvent) {}); err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestA003_EmptyResponse(t *testing.T) {
	var got []agent.AgentEvent
	err := agent.New(&scripted.Provider{Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}}).Run(context.Background(), "", func(event agent.AgentEvent) {
		got = append(got, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []agent.AgentEvent{{Type: agent.RunStarted}, {Type: agent.RunCompleted}}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %#v; want %#v", got, want)
	}
}

// Track cleanup at the provider boundary without duplicating the iterator.
type closeTracker struct {
	provider.Stream
	closes   int
	closeErr error
}

func (s *closeTracker) Close() error {
	s.closes++
	return errors.Join(s.Stream.Close(), s.closeErr)
}

type trackingProvider struct {
	inner    provider.Provider
	last     *closeTracker
	closeErr error
}

func (p *trackingProvider) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	s, err := p.inner.Stream(ctx, req)
	if err != nil {
		return nil, err
	}
	p.last = &closeTracker{Stream: s, closeErr: p.closeErr}
	return p.last, nil
}

func TestA004_CloseBeforeCompletion(t *testing.T) {
	p := &trackingProvider{inner: &scripted.Provider{Events: []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "done"},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
	}}}
	completed := false
	err := agent.New(p).Run(context.Background(), "finish", func(event agent.AgentEvent) {
		if event.Type == agent.RunCompleted {
			completed = true
			if p.last == nil || p.last.closes != 1 {
				t.Error("stream must be closed exactly once before completion")
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !completed || p.last == nil || p.last.closes != 1 {
		t.Fatal("missing completion or incorrect resource cleanup")
	}
}

func TestA005_OpenFailure(t *testing.T) {
	cause := errors.New("open failed")
	p := &trackingProvider{inner: &scripted.Provider{OpenErr: cause}}
	var got []agent.AgentEvent
	err := agent.New(p).Run(context.Background(), "prompt", func(event agent.AgentEvent) {
		got = append(got, event)
	})
	if !errors.Is(err, cause) {
		t.Fatalf("error = %v; want %v", err, cause)
	}
	want := []agent.AgentEvent{{Type: agent.RunStarted}, {Type: agent.RunFailed}}
	if !slices.Equal(got, want) || p.last != nil {
		t.Fatalf("events = %#v; want %#v; no stream should be opened", got, want)
	}
}

func TestA006_ToA009_StreamFailures(t *testing.T) {
	iterationErr := errors.New("iteration failed")
	closeErr := errors.New("close failed")
	textEvent := provider.StreamEvent{Type: provider.EventTextDelta, Text: "partial"}

	tests := []struct {
		name     string
		events   []provider.StreamEvent
		endErr   error
		closeErr error
		wantErr  error
	}{
		{"A006 midstream failure", []provider.StreamEvent{textEvent}, iterationErr, nil, iterationErr},
		{"A007 close failure", []provider.StreamEvent{textEvent, {Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}, nil, closeErr, closeErr},
		{"A008 invalid event", []provider.StreamEvent{textEvent, {Type: "unknown"}}, nil, nil, agent.ErrInvalidEvent},
		{"A009 iteration and close failures", []provider.StreamEvent{textEvent}, iterationErr, closeErr, iterationErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &trackingProvider{
				inner:    &scripted.Provider{Events: tt.events, EndErr: tt.endErr},
				closeErr: tt.closeErr,
			}
			var got []agent.AgentEvent
			err := agent.New(p).Run(context.Background(), "prompt", func(event agent.AgentEvent) {
				got = append(got, event)
				if event.Type == agent.RunFailed && (p.last == nil || p.last.closes != 1) {
					t.Error("failure must follow stream cleanup")
				}
			})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v; want %v", err, tt.wantErr)
			}
			if tt.closeErr != nil && !errors.Is(err, tt.closeErr) {
				t.Fatalf("cleanup error lost: %v", err)
			}
			want := []agent.AgentEvent{
				{Type: agent.RunStarted},
				{Type: agent.TextDelta, Text: "partial"},
				{Type: agent.RunFailed},
			}
			if !slices.Equal(got, want) || p.last == nil || p.last.closes != 1 {
				t.Fatalf("events = %#v; want %#v; stream must close exactly once", got, want)
			}
		})
	}
}

func TestA010_PreCancelledRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Any provider call would cause a sticky unexpected-call failure.
	p := scripted.NewSequence()
	var got []agent.AgentEvent
	err := agent.New(p).Run(ctx, "prompt", func(event agent.AgentEvent) {
		got = append(got, event)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v; want context.Canceled", err)
	}
	if err := p.Verify(); err != nil {
		t.Fatal(err)
	}
	want := []agent.AgentEvent{{Type: agent.RunStarted}, {Type: agent.RunCancelled}}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %#v; want %#v", got, want)
	}
}

func TestA011_CancelDuringStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &trackingProvider{inner: &scripted.Provider{Events: []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "first"},
		{Type: provider.EventTextDelta, Text: "must not emit"},
	}}}
	var got []agent.AgentEvent
	err := agent.New(p).Run(ctx, "prompt", func(event agent.AgentEvent) {
		got = append(got, event)
		if event.Type == agent.TextDelta {
			cancel()
		}
		if event.Type == agent.RunCancelled && (p.last == nil || p.last.closes != 1) {
			t.Error("cancellation must follow stream cleanup")
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v; want context.Canceled", err)
	}
	want := []agent.AgentEvent{
		{Type: agent.RunStarted},
		{Type: agent.TextDelta, Text: "first"},
		{Type: agent.RunCancelled},
	}
	if !slices.Equal(got, want) || p.last == nil || p.last.closes != 1 {
		t.Fatalf("events = %#v; want %#v; stream must close exactly once", got, want)
	}
}

func TestA012_NilCallback(t *testing.T) {
	if err := agent.New(&scripted.Provider{Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}}).Run(context.Background(), "prompt", nil); err != nil {
		t.Fatal(err)
	}
}

func TestA016_CompletionBoundary(t *testing.T) {
	lost := errors.New("connection lost after completion")
	start := provider.StreamEvent{Type: provider.EventToolCallStart, CallID: "a", Name: "read"}
	args := provider.StreamEvent{Type: provider.EventToolArgumentsDelta, CallID: "a", Text: "{}"}
	end := provider.StreamEvent{Type: provider.EventToolCallEnd, CallID: "a"}
	done := provider.StreamEvent{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls}
	tests := []struct {
		name   string
		events []provider.StreamEvent
		endErr error
		want   error
	}{
		{"clean EOF without marker", []provider.StreamEvent{start, args, end}, nil, agent.ErrIncompleteResponse},
		{"valid tool call not executed yet", []provider.StreamEvent{start, args, end, done}, nil, agent.ErrToolsUnavailable},
		{"transport failure after marker", []provider.StreamEvent{start, args, end, done}, lost, lost},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &trackingProvider{inner: &scripted.Provider{Events: tt.events, EndErr: tt.endErr}}
			var got []agent.AgentEvent
			err := agent.New(p).Run(context.Background(), "prompt", func(event agent.AgentEvent) {
				got = append(got, event)
				if event.Type == agent.RunFailed && (p.last == nil || p.last.closes != 1) {
					t.Error("failure must follow stream cleanup")
				}
			})
			want := []agent.AgentEvent{{Type: agent.RunStarted}, {Type: agent.RunFailed}}
			if !errors.Is(err, tt.want) || !slices.Equal(got, want) || p.last == nil || p.last.closes != 1 {
				t.Fatalf("error=%v events=%#v; want %v and failed run after cleanup", err, got, tt.want)
			}
		})
	}
}

package agent_test

import (
	"context"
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
		Want:   provider.CompletionRequest{Prompt: "Inspect the repository"},
		Events: []provider.StreamEvent{{Type: provider.EventTextDelta, Text: "ok"}},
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
	err := agent.New(&scripted.Provider{}).Run(context.Background(), "", func(event agent.AgentEvent) {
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
	closes int
}

func (s *closeTracker) Close() error {
	s.closes++
	return s.Stream.Close()
}

type trackingProvider struct {
	inner provider.Provider
	last  *closeTracker
}

func (p *trackingProvider) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	s, err := p.inner.Stream(ctx, req)
	if err != nil {
		return nil, err
	}
	p.last = &closeTracker{Stream: s}
	return p.last, nil
}

func TestA004_CloseBeforeCompletion(t *testing.T) {
	p := &trackingProvider{inner: &scripted.Provider{Events: []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "done"},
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

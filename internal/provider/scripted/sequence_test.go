package scripted_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
)

func turn(prompt, text string) scripted.Turn {
	return scripted.Turn{
		Want:   provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage(prompt)}},
		Events: []provider.StreamEvent{{Type: provider.EventTextDelta, Text: text}},
	}
}

func consume(t *testing.T, p provider.Provider, prompt string) string {
	t.Helper()
	s, err := p.Stream(context.Background(), provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage(prompt)}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	var text string
	for s.Next() {
		text += s.Event().Text
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return text
}

func TestP008_OrderedTurns(t *testing.T) {
	p := scripted.NewSequence(turn("first", "one"), turn("second", "two"))
	if got := consume(t, p, "first"); got != "one" {
		t.Fatalf("first response = %q", got)
	}
	if got := consume(t, p, "second"); got != "two" {
		t.Fatalf("second response = %q", got)
	}
	if err := p.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestP009_RequestMismatch(t *testing.T) {
	p := scripted.NewSequence(turn("expected", "one"))
	s, err := p.Stream(context.Background(), provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("wrong")}})
	if s != nil || !errors.Is(err, scripted.ErrRequestMismatch) {
		t.Fatalf("stream=%v err=%v; want request mismatch", s, err)
	}
	// A caller must not be able to conceal an unexpected request by retrying.
	if !errors.Is(p.Verify(), scripted.ErrRequestMismatch) {
		t.Fatal("verification must retain the mismatch")
	}
}

func TestP010_ExtraCall(t *testing.T) {
	p := scripted.NewSequence(turn("first", "one"))
	consume(t, p, "first")
	s, err := p.Stream(context.Background(), provider.CompletionRequest{})
	if s != nil || !errors.Is(err, scripted.ErrUnexpectedCall) {
		t.Fatalf("stream=%v err=%v; want unexpected call", s, err)
	}
	if !errors.Is(p.Verify(), scripted.ErrUnexpectedCall) {
		t.Fatal("verification must retain the extra call")
	}
}

func TestP011_MissingCall(t *testing.T) {
	p := scripted.NewSequence(turn("first", "one"), turn("second", "two"))
	consume(t, p, "first")
	if !errors.Is(p.Verify(), scripted.ErrUnconsumedTurns) {
		t.Fatal("verification must detect missing calls")
	}
}

func TestP012_CancelBeforeRequest(t *testing.T) {
	p := scripted.NewSequence(turn("first", "one"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s, err := p.Stream(ctx, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("first")}})
	if s != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("stream=%v err=%v; want cancellation", s, err)
	}
	if got := consume(t, p, "first"); got != "one" {
		t.Fatal(got)
	}
	if err := p.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestP013_ScriptedOpenErrorConsumesTurn(t *testing.T) {
	want := errors.New("simulated open failure")
	p := scripted.NewSequence(
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("first")}}, OpenErr: want},
		turn("second", "two"),
	)
	s, err := p.Stream(context.Background(), provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("first")}})
	if s != nil || !errors.Is(err, want) {
		t.Fatalf("stream=%v err=%v; want scripted failure", s, err)
	}
	if got := consume(t, p, "second"); got != "two" {
		t.Fatal(got)
	}
	if err := p.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestP014_PreCanceledUnexpectedCall(t *testing.T) {
	p := scripted.NewSequence()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s, err := p.Stream(ctx, provider.CompletionRequest{})
	if s != nil || !errors.Is(err, scripted.ErrUnexpectedCall) {
		t.Fatalf("stream=%v err=%v; want unexpected call", s, err)
	}
	if !errors.Is(p.Verify(), scripted.ErrUnexpectedCall) {
		t.Fatal("verification must retain the extra call")
	}
}

func TestP015_PreCanceledMismatchedCall(t *testing.T) {
	p := scripted.NewSequence(turn("expected", "one"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s, err := p.Stream(ctx, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("wrong")}})
	if s != nil || !errors.Is(err, scripted.ErrRequestMismatch) {
		t.Fatalf("stream=%v err=%v; want request mismatch", s, err)
	}
	if !errors.Is(p.Verify(), scripted.ErrRequestMismatch) {
		t.Fatal("verification must retain the mismatch")
	}
}

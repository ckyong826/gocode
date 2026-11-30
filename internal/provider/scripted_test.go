package provider_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
)

func TestP001_StreamTextInOrder(t *testing.T) {
	want := []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "Hello"},
		{Type: provider.EventTextDelta, Text: " "},
		{Type: provider.EventTextDelta, Text: "World"},
	}
	var p provider.Provider = &scripted.Provider{Events: want}

	stream, err := p.Stream(context.Background(), provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("Say hello")}})
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	t.Cleanup(func() {
		if err := stream.Close(); err != nil {
			t.Errorf("close stream: %v", err)
		}
	})

	var got []provider.StreamEvent
	var text strings.Builder
	for stream.Next() {
		event := stream.Event()
		got = append(got, event)
		text.WriteString(event.Text)
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("iterate stream: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("event count = %d; want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d = %#v; want %#v", i, got[i], want[i])
		}
	}
	if text.String() != "Hello World" {
		t.Errorf("text = %q; want %q", text.String(), "Hello World")
	}
	if stream.Next() {
		t.Error("exhausted stream returned another event")
	}
}

func openStream(t *testing.T, ctx context.Context, p provider.Provider) provider.Stream {
	t.Helper()
	s, err := p.Stream(ctx, provider.CompletionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestP002_EmptyStream(t *testing.T) {
	s := openStream(t, context.Background(), &scripted.Provider{})
	if s.Next() || s.Next() || s.Err() != nil {
		t.Fatal("empty stream must end cleanly")
	}
}

func TestP003_OpenError(t *testing.T) {
	want := errors.New("connection failed")
	p := &scripted.Provider{OpenErr: want}
	s, err := p.Stream(context.Background(), provider.CompletionRequest{})
	if s != nil || !errors.Is(err, want) {
		t.Fatalf("stream=%v, err=%v; want nil stream and open error", s, err)
	}
}

func TestP004_MidStreamError(t *testing.T) {
	want := errors.New("connection lost")
	event := provider.StreamEvent{Type: provider.EventTextDelta, Text: "partial"}
	s := openStream(t, context.Background(), &scripted.Provider{Events: []provider.StreamEvent{event}, EndErr: want})
	if !s.Next() || s.Event() != event || s.Err() != nil {
		t.Fatal("expected partial event before failure")
	}
	if s.Next() || s.Next() || !errors.Is(s.Err(), want) {
		t.Fatal("expected terminal iteration error")
	}
}

// This tests cancellation between events, not cancellation of a blocked network read.
func TestP005_CancelBetweenEvents(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := []provider.StreamEvent{{Text: "one"}, {Text: "two"}}
	s := openStream(t, ctx, &scripted.Provider{Events: events})
	if !s.Next() {
		t.Fatal("expected first event")
	}
	cancel()
	if s.Next() || !errors.Is(s.Err(), context.Canceled) {
		t.Fatal("expected cancellation before next event")
	}
}

func TestP006_EarlyClose(t *testing.T) {
	s := openStream(t, context.Background(), &scripted.Provider{Events: []provider.StreamEvent{{Text: "unread"}}})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s.Next() || s.Err() != nil {
		t.Fatal("closed stream must not yield events")
	}
}

func TestP007_RepeatedClose(t *testing.T) {
	s := openStream(t, context.Background(), &scripted.Provider{})
	for i := 0; i < 2; i++ {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if s.Next() || s.Err() != nil {
		t.Fatal("repeated close must leave stream closed")
	}
}

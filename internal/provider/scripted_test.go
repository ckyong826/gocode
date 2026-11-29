package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// scriptedProvider is test-only. Its implementation is intentionally pending
// so P001 starts in the RED phase of TDD.
type scriptedProvider struct {
	events []StreamEvent
}

func (p *scriptedProvider) Stream(_ context.Context, _ CompletionRequest) (Stream, error) {
	return nil, errors.New("scripted provider not implemented")
}

var _ Provider = (*scriptedProvider)(nil)

func TestStreamTextInOrder(t *testing.T) {
	want := []StreamEvent{
		{Type: EventTextDelta, Text: "Hello"},
		{Type: EventTextDelta, Text: " "},
		{Type: EventTextDelta, Text: "World"},
	}
	var p Provider = &scriptedProvider{events: want}

	stream, err := p.Stream(context.Background(), CompletionRequest{Prompt: "Say hello"})
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	t.Cleanup(func() {
		if err := stream.Close(); err != nil {
			t.Errorf("close stream: %v", err)
		}
	})

	var got []StreamEvent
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

package provider

import "context"

// Provider opens a single model response stream.
type Provider interface {
	Stream(ctx context.Context, req CompletionRequest) (Stream, error)
}

// CompletionRequest is deliberately minimal until message semantics are defined.
type CompletionRequest struct {
	Prompt string
}

type EventType string

const EventTextDelta EventType = "text_delta"

type StreamEvent struct {
	Type EventType
	Text string
}

// Stream is consumed by one goroutine. Call Event only after Next returns true.
// Err reports iteration errors; Close releases resources even on early exit.
type Stream interface {
	Next() bool
	Event() StreamEvent
	Err() error
	Close() error
}

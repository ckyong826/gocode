package provider

import (
	"context"
	"errors"
)

// ErrRequestLimit indicates that a request exceeds a provider's local budget.
// No model request was sent.
var ErrRequestLimit = errors.New("model request exceeds byte limit")

// Provider opens one model response stream. On success it returns a non-nil
// Stream owned by the caller, who must Close it even after iteration fails.
// On an opening error it returns a nil Stream and a non-nil error.
// The supplied context governs opening and subsequent iteration; cancellation
// must unblock a waiting Next call. No automatic response replay is implied.
type Provider interface {
	Stream(ctx context.Context, req CompletionRequest) (Stream, error)
}

type EventType string

const (
	EventTextDelta          EventType = "text_delta"
	EventReasoningDelta     EventType = "reasoning_delta"
	EventToolCallStart      EventType = "tool_call_start"
	EventToolArgumentsDelta EventType = "tool_arguments_delta"
	EventToolCallEnd        EventType = "tool_call_end"
	EventResponseCompleted  EventType = "response_completed"
)

type FinishReason string

const (
	FinishStop          FinishReason = "stop"
	FinishToolCalls     FinishReason = "tool_calls"
	FinishLength        FinishReason = "length"
	FinishContentFilter FinishReason = "content_filter"
)

// Usage is optional. Known distinguishes a reported zero from missing usage.
type Usage struct {
	Known        bool
	InputTokens  int64
	OutputTokens int64
}

// Valid reports whether the optional usage payload satisfies its normalized contract.
func (u Usage) Valid() bool {
	return u.InputTokens >= 0 && u.OutputTokens >= 0 && (u.Known || u == (Usage{}))
}

// StreamEvent is a normalized value. Text is used for text/argument deltas;
// CallID identifies a tool call; Name is set on start only. FinishReason and
// Usage belong to the final response event. Unused fields must be zero.
// Calls may be interleaved; their start order defines content order.
// A complete response requires a response-completed event and clean iterator
// exhaustion. An adapter may define logical EOF using its protocol terminator.
type StreamEvent struct {
	Type         EventType
	Text         string
	CallID       string
	Name         string
	FinishReason FinishReason
	Usage        Usage
}

// Stream is a pull iterator consumed by one goroutine; its methods must not
// be called concurrently. Cancel the provider context to interrupt a blocked
// Next instead of calling Close concurrently.
//
// Next advances once, blocking when necessary. False is terminal and all
// subsequent Next calls return false. Err distinguishes clean exhaustion
// (nil) from iteration failure (including observed context cancellation).
// Event is valid only after a successful Next and before the next Next or Close;
// repeated Event calls do not advance the stream.
// Close is idempotent, releases resources even after early exit, and prevents
// further iteration. Cleanup errors are returned by Close, not Err. Early
// closure alone is not an iteration failure; Err retains any observed error.
type Stream interface {
	Next() bool
	Event() StreamEvent
	Err() error
	Close() error
}

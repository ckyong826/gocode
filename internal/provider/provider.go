package provider

import "context"

// Provider opens one model response stream. On success it returns a non-nil
// Stream owned by the caller, who must Close it even after iteration fails.
// On an opening error it returns a nil Stream and a non-nil error.
// The supplied context governs opening and subsequent iteration; cancellation
// must unblock a waiting Next call. No automatic response replay is implied.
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

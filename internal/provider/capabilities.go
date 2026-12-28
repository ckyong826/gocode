package provider

import (
	"context"
	"errors"
)

// Capabilities describes the configured adapter, not an inferred model name.
// Zero window/input/output limits mean unknown. Generation is the allowance
// actually encoded by the adapter, not a guessed model maximum.
type Capabilities struct {
	Model, Dialect        string
	Window, Input, Output int
	Generation            int
	RequiresToolReasoning bool
	CanCount              bool
	CanCompact            bool
}

// Prepared owns a frozen request. Send is single-use; WireBytes reports the
// serialized body without exposing provider-private data or credentials.
type Prepared interface {
	WireBytes() int
	Send(context.Context) (Stream, error)
}

// CountingPrepared is optional and must count the same frozen input that Send
// will use. The runtime never calls it without explicit opt-in.
type CountingPrepared interface {
	Prepared
	Count(context.Context) (int, error)
}

// CapabilityProvider is independent of request preparation.
type CapabilityProvider interface {
	Capabilities() Capabilities
}

// AppendOnlyPrepared proves that a frozen request adds messages to an
// identical previous wire input. The returned bound includes conservative
// framing overhead. False requires full local estimation.
type AppendOnlyPrepared interface {
	Prepared
	AddedInputBytes(previous Prepared) (int, bool)
}

type PreparingProvider interface {
	Provider
	CapabilityProvider
	Prepare(CompletionRequest) (Prepared, error)
}

// NativeCompactionRequest is sent only to adapters that explicitly advertise
// Capabilities.CanCompact and implement NativeCompactor.
type NativeCompactionRequest struct {
	Messages        []Message
	Focus           string
	MaxOutputTokens int
}

// NativeCompactionResult holds the portable summary and optional provider-private
// continuation state. OpaqueState must never be leaked to portable callers.
type NativeCompactionResult struct {
	Summary     string
	Usage       Usage
	OpaqueState string
}

// NativeCompactor is implemented only by provider adapters that natively support
// server-side or adapter-native context compaction.
type NativeCompactor interface {
	Compact(ctx context.Context, req NativeCompactionRequest) (NativeCompactionResult, error)
}

type FailureKind string

const (
	FailureUnknown    FailureKind = "unknown"
	FailureLocalLimit FailureKind = "local_limit"
	FailureContext    FailureKind = "context_overflow"
	FailureInvalid    FailureKind = "invalid_request"
	FailureAuth       FailureKind = "authentication"
	FailurePermission FailureKind = "permission"
	FailureRate       FailureKind = "rate_limit"
	FailureTransient  FailureKind = "transient"
	FailureIncomplete FailureKind = "incomplete_stream"
	FailureCancelled  FailureKind = "cancelled"
)

// Failure carries only bounded adapter-generated evidence. Never construct it
// from unfiltered response bodies, URLs or authentication material.
type Failure struct {
	Kind    FailureKind
	Message string
}

func (f *Failure) Error() string { return f.Message }

func Classify(err error) FailureKind {
	var f *Failure
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return FailureCancelled
	case errors.Is(err, ErrRequestLimit):
		return FailureLocalLimit
	case errors.As(err, &f):
		return f.Kind
	default:
		return FailureUnknown
	}
}

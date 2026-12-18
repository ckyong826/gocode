// Package agent orchestrates model interactions independently of the client.
package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
	"github.com/ckyong826/gocode/internal/trace"
)

var (
	ErrNoProvider       = errors.New("agent has no provider")
	ErrNilStream        = errors.New("provider returned a nil stream")
	ErrInvalidEvent     = errors.New("invalid provider stream event")
	ErrToolsUnavailable = errors.New("tool execution unavailable")
	ErrRunLimit         = errors.New("agent run limit reached")
)

// LimitReason identifies which run budget was exhausted.
type LimitReason string

const (
	LimitRuntime        LimitReason = "runtime"
	LimitContextBytes   LimitReason = "context_bytes"
	LimitContextTokens  LimitReason = "context_tokens"
	LimitProviderBytes  LimitReason = "provider_request_bytes"
	LimitModelTurns     LimitReason = "model_turns"
	LimitRunTokens      LimitReason = "run_tokens"
	LimitToolCalls      LimitReason = "tool_calls"
	LimitResponseBytes  LimitReason = "response_bytes"
	LimitResponseEvents LimitReason = "response_events"
)

// LimitError preserves errors.Is(err, ErrRunLimit) and adds actionable detail.
type LimitError struct {
	Reason LimitReason
	Used   int
	Limit  int
}

func (e *LimitError) Error() string {
	message := "agent run limit reached: " + string(e.Reason)
	if e.Limit > 0 {
		message = fmt.Sprintf("%s (%d / %d)", message, e.Used, e.Limit)
	}
	if e.Reason == LimitContextBytes || e.Reason == LimitContextTokens || e.Reason == LimitProviderBytes {
		message += "; reduce the prompt or start a new session"
	}
	return message
}

func (e *LimitError) Unwrap() error { return ErrRunLimit }

// Agent owns orchestration, not the provider's transport or the client's UI.
// Runs on the same instance must be sequential; the caller owns concurrency.
type Agent struct {
	provider provider.Provider
	executor *tool.Executor
	limits   Limits
}

func New(p provider.Provider) *Agent {
	return &Agent{provider: p, limits: defaultLimits()}
}

// Run executes a bounded, sequential agent loop. The callback is synchronous and
// must not panic or re-enter Run. A nil callback discards events. Each normal
// return emits exactly one terminal event, after stream cleanup. Cancellation
// observed on the run context takes precedence over successful completion;
// a provider error without run-context cancellation is a failed run.
func (a *Agent) Run(ctx context.Context, prompt string, emit func(AgentEvent)) error {
	return a.RunWithTrace(ctx, prompt, emit, nil)
}

// RunWithTrace optionally records one run using a fresh recorder. The caller
// owns its writer. A trace failure stops further work and is returned to the
// caller; an already-executed action is never rolled back.
func (a *Agent) RunWithTrace(ctx context.Context, prompt string, emit func(AgentEvent), recorder *trace.Recorder) error {
	return a.run(ctx, prompt, func(_ context.Context, e AgentEvent) {
		if emit != nil {
			emit(e)
		}
	}, recorder, nil, nil)
}

func (a *Agent) run(ctx context.Context, prompt string, sink func(context.Context, AgentEvent), recorder *trace.Recorder, input *ConversationInput, result *ConversationResult) error {
	runCtx, cancel := context.WithTimeout(ctx, a.limits.MaxRuntime)
	defer cancel()
	emit := func(e AgentEvent) {
		if sink != nil {
			sink(runCtx, e)
		}
	}
	emit(AgentEvent{Type: RunStarted})
	err := recordTrace(recorder, trace.Event{Type: trace.RunStarted})
	if err == nil {
		err = a.runLoop(runCtx, prompt, sink, recorder, input, result)
	}
	terminal := RunCompleted
	if cancelled := ctx.Err(); cancelled != nil {
		if !errors.Is(err, cancelled) {
			err = errors.Join(err, cancelled)
		}
		terminal = RunCancelled
	} else if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		if !errors.Is(err, ErrRunLimit) {
			err = errors.Join(err, &LimitError{Reason: LimitRuntime})
		}
	}
	if terminal != RunCancelled {
		switch {
		case errors.Is(err, ErrRunLimit):
			terminal = RunLimitReached
		case err != nil:
			terminal = RunFailed
		}
	}
	if !errors.Is(err, ErrTrace) {
		if traceErr := recordTrace(recorder, trace.Event{Type: trace.EventType(terminal)}); traceErr != nil {
			err = errors.Join(err, traceErr)
			if terminal == RunCompleted {
				terminal = RunFailed
			}
		}
	}
	emit(AgentEvent{Type: terminal})
	return err
}

func (a *Agent) runModel(ctx context.Context, prepared provider.Prepared, emit func(AgentEvent), recorder *trace.Recorder, turn uint64) (response modelResponse, err error) {
	if err := ctx.Err(); err != nil {
		return modelResponse{}, err
	}
	if a.provider == nil {
		return modelResponse{}, ErrNoProvider
	}
	stream, err := prepared.Send(ctx)
	if err != nil {
		if errors.Is(err, provider.ErrRequestLimit) {
			return modelResponse{}, errors.Join(&LimitError{Reason: LimitProviderBytes}, err)
		}
		return modelResponse{}, fmt.Errorf("open model stream: %w", err)
	}
	if stream == nil {
		return modelResponse{}, ErrNilStream
	}
	defer func() {
		if closeErr := stream.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close model stream: %w", closeErr))
			response = modelResponse{}
		}
	}()

	var assembler responseAssembler
	bytes, events := 0, 0
	for {
		if err := ctx.Err(); err != nil {
			return modelResponse{}, err
		}
		if !stream.Next() {
			break
		}
		if err := ctx.Err(); err != nil {
			return modelResponse{}, err
		}
		event := stream.Event()
		events++
		bytes += len(event.Text) + len(event.CallID) + len(event.Name) + len(event.Type) + len(event.FinishReason)
		if events > maxResponseEvents {
			return modelResponse{}, &LimitError{Reason: LimitResponseEvents, Used: events, Limit: maxResponseEvents}
		}
		if bytes > maxResponseBytes {
			return modelResponse{}, &LimitError{Reason: LimitResponseBytes, Used: bytes, Limit: maxResponseBytes}
		}
		if err := assembler.Accept(event); err != nil {
			return modelResponse{}, err
		}
		if event.Type != provider.EventResponseCompleted {
			if err := recordTrace(recorder, trace.Event{Type: trace.ModelDelta, Turn: turn}); err != nil {
				return modelResponse{}, err
			}
		}
		switch event.Type {
		case provider.EventTextDelta:
			emit(AgentEvent{Type: TextDelta, Text: event.Text})
		case provider.EventReasoningDelta:
			emit(AgentEvent{Type: ReasoningDelta, Text: event.Text})
		}
	}
	if err := stream.Err(); err != nil {
		return modelResponse{}, fmt.Errorf("iterate model stream: %w", err)
	}
	return assembler.Finish()
}

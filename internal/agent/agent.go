// Package agent orchestrates model interactions independently of the client.
package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/ckyong826/gocode/internal/provider"
)

var (
	ErrNoProvider   = errors.New("agent has no provider")
	ErrNilStream    = errors.New("provider returned a nil stream")
	ErrInvalidEvent = errors.New("unsupported provider stream event")
)

// Agent owns orchestration, not the provider's transport or the client's UI.
// Runs on the same instance must be sequential; the caller owns concurrency.
type Agent struct {
	provider provider.Provider
}

func New(p provider.Provider) *Agent {
	return &Agent{provider: p}
}

// Run executes a single model interaction. The callback is synchronous and
// must not panic or re-enter Run. A nil callback discards events. Each normal
// return emits exactly one terminal event, after stream cleanup. Cancellation
// observed on the run context takes precedence over successful completion;
// a provider error without run-context cancellation is a failed run.
func (a *Agent) Run(ctx context.Context, prompt string, emit func(AgentEvent)) error {
	if emit == nil {
		emit = func(AgentEvent) {}
	}
	emit(AgentEvent{Type: RunStarted})

	err := a.runModel(ctx, prompt, emit)
	if cancelled := ctx.Err(); cancelled != nil {
		if !errors.Is(err, cancelled) {
			err = errors.Join(err, cancelled)
		}
		emit(AgentEvent{Type: RunCancelled})
		return err
	}
	if err != nil {
		emit(AgentEvent{Type: RunFailed})
		return err
	}
	emit(AgentEvent{Type: RunCompleted})
	return nil
}

func (a *Agent) runModel(ctx context.Context, prompt string, emit func(AgentEvent)) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.provider == nil {
		return ErrNoProvider
	}
	stream, err := a.provider.Stream(ctx, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage(prompt)}})
	if err != nil {
		return fmt.Errorf("open model stream: %w", err)
	}
	if stream == nil {
		return ErrNilStream
	}
	defer func() {
		if closeErr := stream.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close model stream: %w", closeErr))
		}
	}()

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !stream.Next() {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		event := stream.Event()
		if event.Type != provider.EventTextDelta {
			return ErrInvalidEvent
		}
		emit(AgentEvent{Type: TextDelta, Text: event.Text})
	}
	if err := stream.Err(); err != nil {
		return fmt.Errorf("iterate model stream: %w", err)
	}
	return nil
}

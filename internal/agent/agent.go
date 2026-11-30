// Package agent orchestrates model interactions independently of the client.
package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/ckyong826/gocode/internal/provider"
)

var (
	ErrNoProvider       = errors.New("agent has no provider")
	ErrNilStream        = errors.New("provider returned a nil stream")
	ErrInvalidEvent     = errors.New("invalid provider stream event")
	ErrToolsUnavailable = errors.New("tool execution not implemented")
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

	response, err := a.runModel(ctx, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage(prompt)}}, emit)
	if err == nil && response.FinishReason == provider.FinishToolCalls {
		// Until the execution pipeline exists, do not report requested tools as executed.
		err = ErrToolsUnavailable
	}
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

func (a *Agent) runModel(ctx context.Context, req provider.CompletionRequest, emit func(AgentEvent)) (response modelResponse, err error) {
	if err := ctx.Err(); err != nil {
		return modelResponse{}, err
	}
	if a.provider == nil {
		return modelResponse{}, ErrNoProvider
	}
	stream, err := a.provider.Stream(ctx, req)
	if err != nil {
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
		if err := assembler.Accept(event); err != nil {
			return modelResponse{}, err
		}
		if event.Type == provider.EventTextDelta {
			emit(AgentEvent{Type: TextDelta, Text: event.Text})
		}
	}
	if err := stream.Err(); err != nil {
		return modelResponse{}, fmt.Errorf("iterate model stream: %w", err)
	}
	return assembler.Finish()
}

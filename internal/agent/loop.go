package agent

import (
	"context"
	"errors"
	"time"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
)

const maxResponseEvents = 100000
const maxResponseBytes = 4 << 20

// Limits are run-local budgets, not provider token limits. Zero selects the
// default; negative values are invalid. Tool batches are not partially run
// when they exceed the remaining budget.
type Limits struct {
	MaxModelTurns int
	MaxToolCalls  int
	MaxRuntime    time.Duration
}

func defaultLimits() Limits {
	return Limits{MaxModelTurns: 32, MaxToolCalls: 64, MaxRuntime: 5 * time.Minute}
}

func NewWithTools(p provider.Provider, executor *tool.Executor, limits Limits) (*Agent, error) {
	if p == nil || executor == nil {
		return nil, errors.New("provider and tool executor are required")
	}
	if limits.MaxModelTurns < 0 || limits.MaxToolCalls < 0 || limits.MaxRuntime < 0 {
		return nil, errors.New("invalid agent limits")
	}
	defaults := defaultLimits()
	if limits.MaxModelTurns == 0 {
		limits.MaxModelTurns = defaults.MaxModelTurns
	}
	if limits.MaxToolCalls == 0 {
		limits.MaxToolCalls = defaults.MaxToolCalls
	}
	if limits.MaxRuntime == 0 {
		limits.MaxRuntime = defaults.MaxRuntime
	}
	return &Agent{provider: p, executor: executor, limits: limits}, nil
}

func (a *Agent) runLoop(ctx context.Context, prompt string, emit func(AgentEvent)) error {
	req := provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage(prompt)}}
	if a.executor != nil {
		req.Tools = a.executor.Definitions()
	}
	seen := make(map[string]bool)
	used := 0
	for turn := 0; turn < a.limits.MaxModelTurns; turn++ {
		response, err := a.runModel(ctx, req, emit)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if response.FinishReason == provider.FinishStop {
			return nil
		}
		if a.executor == nil {
			return ErrToolsUnavailable
		}
		var calls []provider.ToolCall
		for _, block := range response.Message.Content {
			if block.Kind == provider.ContentToolCall {
				if seen[block.Call.ID] {
					return ErrInvalidEvent
				}
				seen[block.Call.ID] = true
				calls = append(calls, block.Call)
			}
		}
		if turn+1 >= a.limits.MaxModelTurns || len(calls) > a.limits.MaxToolCalls-used {
			return ErrRunLimit
		}
		req.Messages = append(req.Messages, response.Message)
		for _, call := range calls {
			if err := ctx.Err(); err != nil {
				return err
			}
			used++
			emit(AgentEvent{Type: ToolRequested, Call: call})
			result, err := a.executor.Execute(ctx, call)
			emit(AgentEvent{Type: ToolCompleted, Result: result})
			if err != nil {
				return err
			}
			req.Messages = append(req.Messages, provider.Message{
				Role:    provider.RoleTool,
				Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: result.ModelResult()}},
			})
		}
	}
	return ErrRunLimit
}

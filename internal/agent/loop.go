package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
	"github.com/ckyong826/gocode/internal/trace"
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

func (a *Agent) runLoop(ctx context.Context, prompt string, sink func(context.Context, AgentEvent), recorder *trace.Recorder, input *ConversationInput, result *ConversationResult) error {
	emit := func(e AgentEvent) {
		if sink != nil {
			sink(ctx, e)
		}
	}
	req := provider.CompletionRequest{}
	seen := make(map[string]bool)
	prefix, budget := 0, DefaultContextBytes
	if input != nil {
		if err := ValidateHistory(input.History); err != nil {
			return err
		}
		if strings.TrimSpace(prompt) == "" || input.MaxContextBytes < 0 || input.MaxContextBytes > DefaultContextBytes {
			return errors.New("invalid conversation input")
		}
		if input.MaxContextBytes > 0 {
			budget = input.MaxContextBytes
		}
		if input.Instructions != "" {
			prefix = 1
		}
		req = a.conversationRequest(*input, true)
		for _, m := range input.History {
			for _, b := range m.Content {
				if b.Kind == provider.ContentToolCall {
					seen[b.Call.ID] = true
				}
			}
		}
	} else {
		req = a.conversationRequest(ConversationInput{Prompt: prompt}, true)
	}
	used := 0
	var sizer requestSizer
	for turn := 0; turn < a.limits.MaxModelTurns; turn++ {
		modelTurn := uint64(turn + 1)
		if err := ctx.Err(); err != nil {
			return err
		}
		// All entry points share the normalized byte guard. Conversation-only
		// diagnostics retain their existing event contract.
		size, err := sizer.Size(req)
		if err != nil {
			return err
		}
		if input != nil {
			result.ContextBytes = size
			emit(AgentEvent{Type: ContextMeasured, ContextBytes: size})
		}
		if size > budget {
			return &LimitError{Reason: LimitContextBytes, Used: size, Limit: budget}
		}
		if err := recordTrace(recorder, trace.Event{Type: trace.ModelStarted, Turn: modelTurn}); err != nil {
			return err
		}
		if input != nil {
			emit(AgentEvent{Type: ModelStarted})
		}
		response, err := a.runModel(ctx, req, emit, recorder, modelTurn)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := recordTrace(recorder, trace.Event{Type: trace.ModelCompleted, Turn: modelTurn}); err != nil {
			return err
		}
		if input != nil {
			result.Usage = response.Usage
			emit(AgentEvent{Type: ModelCompleted})
			emit(AgentEvent{Type: ModelUsage, Usage: response.Usage})
		}
		if response.FinishReason == provider.FinishStop {
			if input != nil {
				req.Messages = append(req.Messages, response.Message)
				result.Messages = cloneMessages(req.Messages[prefix:])
				size, err := sizer.Size(req)
				if err != nil {
					return err
				}
				result.ContextBytes = size
			}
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
		if turn+1 >= a.limits.MaxModelTurns {
			return &LimitError{Reason: LimitModelTurns, Used: turn + 2, Limit: a.limits.MaxModelTurns}
		}
		if len(calls) > a.limits.MaxToolCalls-used {
			return &LimitError{Reason: LimitToolCalls, Used: used + len(calls), Limit: a.limits.MaxToolCalls}
		}
		req.Messages = append(req.Messages, response.Message)
		for _, call := range calls {
			if err := ctx.Err(); err != nil {
				return err
			}
			used++
			// Locally generated ID avoids passing provider identifiers to the
			// recorder; its own persisted ID mapping remains authoritative.
			traceID := fmt.Sprintf("agent-%d", used)
			if err := recordTrace(recorder, trace.Event{Type: trace.ToolRequested, Turn: modelTurn, CallID: traceID}); err != nil {
				return err
			}
			emit(AgentEvent{Type: ToolRequested, Call: call})
			var output func(context.Context, tool.OutputDelta)
			if input != nil && sink != nil {
				output = func(outputCtx context.Context, delta tool.OutputDelta) {
					sink(outputCtx, AgentEvent{Type: ToolOutputDelta, Output: delta})
				}
			}
			result, err := a.executor.ExecuteWithOutput(ctx, call, output)
			traceErr := recordTrace(recorder, trace.Event{
				Type: trace.ToolCompleted, Turn: modelTurn, CallID: traceID,
				Status: trace.Status(result.Status), ExitCode: result.ExitCode,
			})
			emit(AgentEvent{Type: ToolCompleted, Result: result})
			if err != nil || traceErr != nil {
				return errors.Join(err, traceErr)
			}
			req.Messages = append(req.Messages, provider.Message{
				Role:    provider.RoleTool,
				Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: result.ModelResult()}},
			})
		}
	}
	return &LimitError{Reason: LimitModelTurns, Used: a.limits.MaxModelTurns, Limit: a.limits.MaxModelTurns}
}

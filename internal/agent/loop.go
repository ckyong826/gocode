package agent

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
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
	seen := make(map[string]bool)
	conversation := ConversationInput{Prompt: prompt}
	if input != nil {
		if strings.TrimSpace(prompt) == "" {
			return errors.New("invalid conversation input")
		}
		conversation = *input
		for _, m := range input.History {
			for _, b := range m.Content {
				if b.Kind == provider.ContentToolCall {
					seen[b.Call.ID] = true
				}
			}
		}
	}
	if a.provider == nil {
		return ErrNoProvider
	}
	engine, err := contextengine.New(a.contextInput(conversation), a.provider)
	if err != nil {
		return err
	}
	used := 0
	var scope *tool.Scope
	if a.executor != nil {
		scope = a.executor.NewScope()
		scope.SetInitial(conversation.Instructions)
	}
	for turn := 0; turn < a.limits.MaxModelTurns; turn++ {
		modelTurn := uint64(turn + 1)
		if err := ctx.Err(); err != nil {
			return err
		}
		prepared, err := engine.Prepare(ctx)
		snapshot := engine.Snapshot()
		if input != nil {
			result.ContextBytes = snapshot.Bytes
			emit(AgentEvent{Type: ContextMeasured, ContextBytes: snapshot.Bytes, ContextTokens: snapshot.Tokens, ContextTokenLimit: snapshot.Budget.Hard})
		}
		if err != nil {
			var limit *contextengine.Limit
			if errors.As(err, &limit) {
				reason := LimitContextBytes
				switch limit.Kind {
				case "tokens":
					reason = LimitContextTokens
				case "wire":
					reason = LimitProviderBytes
				}
				return &LimitError{Reason: reason, Used: limit.Used, Limit: limit.Bound}
			}
			if errors.Is(err, provider.ErrRequestLimit) {
				return errors.Join(&LimitError{Reason: LimitProviderBytes}, err)
			}
			return err
		}
		var budgetRecord journal.Record
		if conversation.BudgetJournal != nil {
			tokens, err := engine.ReservationTokens(prepared)
			if err != nil {
				return err
			}
			chargeID := rand.Text()
			budgetRecord = journal.Record{
				FormatVersion: 2, RecordID: chargeID + "-reserve", SessionID: conversation.SessionID,
				TaskID: conversation.TaskID, AgentID: conversation.AgentID, Kind: journal.KindBudget,
				Budget: &journal.Budget{ChargeID: chargeID, ReservedTokens: tokens},
			}
			if err := conversation.BudgetJournal.Append(budgetRecord); err != nil {
				if errors.Is(err, journal.ErrBudgetLimitExceeded) {
					return errors.Join(&LimitError{Reason: LimitRunTokens}, err)
				}
				return fmt.Errorf("save model token reservation: %w", err)
			}
		}
		if err := recordTrace(recorder, trace.Event{Type: trace.ModelStarted, Turn: modelTurn}); err != nil {
			return err
		}
		if input != nil {
			emit(AgentEvent{Type: ModelStarted})
		}
		response, err := a.runModel(ctx, prepared, emit, recorder, modelTurn)
		if err != nil {
			return err
		}
		if conversation.BudgetJournal != nil && response.Usage.Known {
			if response.Usage.OutputTokens > math.MaxInt64-response.Usage.InputTokens {
				return errors.New("reported model token usage exceeds supported range")
			}
			used := response.Usage.InputTokens + response.Usage.OutputTokens
			chargeID := budgetRecord.Budget.ChargeID
			budgetRecord.RecordID = chargeID + "-usage"
			budgetRecord.Budget = &journal.Budget{ChargeID: chargeID, UsedTokens: &used}
			if err := conversation.BudgetJournal.Append(budgetRecord); err != nil {
				return fmt.Errorf("save model token usage: %w", err)
			}
		}
		if conversation.AgentJournal != nil {
			saved := response.Message
			saved.Content = slices.DeleteFunc(slices.Clone(saved.Content), func(block provider.ContentBlock) bool {
				return block.Kind == provider.ContentReasoning
			})
			if err := conversation.AgentJournal.Append(journal.Record{
				FormatVersion: 2, RecordID: "response-" + rand.Text(), SessionID: conversation.SessionID,
				TaskID: conversation.TaskID, AgentID: conversation.AgentID, Kind: journal.KindCompletedResponse,
				Response: &saved,
			}); err != nil {
				return fmt.Errorf("save completed response: %w", err)
			}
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
		engine.Observe(response.Usage)
		if scope != nil {
			scope.MarkObserved()
		}
		if response.FinishReason == provider.FinishStop {
			if err := engine.AppendAssistant(response.Message, response.FinishReason); err != nil {
				return err
			}
			if input != nil {
				result.Messages, err = engine.Completed()
				if err != nil {
					return err
				}
				size, err := engine.Bytes()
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
		if err := engine.AppendAssistant(response.Message, response.FinishReason); err != nil {
			return err
		}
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
			result, err := a.executeTool(ctx, conversation, call, output, scope)
			if errors.Is(err, errToolJournal) {
				return err
			}
			traceErr := recordTrace(recorder, trace.Event{
				Type: trace.ToolCompleted, Turn: modelTurn, CallID: traceID,
				Status: trace.Status(result.Status), ExitCode: result.ExitCode,
			})
			emit(AgentEvent{Type: ToolCompleted, Result: result})
			if err != nil || traceErr != nil {
				return errors.Join(err, traceErr)
			}
			if err := engine.AppendTool(result.ModelResult()); err != nil {
				return err
			}
		}
	}
	return &LimitError{Reason: LimitModelTurns, Used: a.limits.MaxModelTurns, Limit: a.limits.MaxModelTurns}
}

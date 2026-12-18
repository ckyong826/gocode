package agent

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
	"github.com/ckyong826/gocode/internal/tool"
)

var errToolJournal = errors.New("tool journal persistence failed")

func (a *Agent) executeTool(ctx context.Context, input ConversationInput, call provider.ToolCall, output func(context.Context, tool.OutputDelta), scope *tool.Scope) (tool.Outcome, error) {
	if input.AgentJournal == nil {
		return a.executor.ExecuteScoped(ctx, call, output, scope)
	}
	operationID := rand.Text()
	base := journal.Record{
		FormatVersion: 2, SessionID: input.SessionID, TaskID: input.TaskID,
		AgentID: input.AgentID, OperationID: operationID,
	}
	started := false
	hooks := &tool.MutationJournalHooks{
		Intent: func(target string) error {
			record := base
			record.RecordID, record.Kind = operationID+"-intent", journal.KindIntent
			record.Intent = &journal.Intent{Tool: call.Name, Target: target, ToolCallID: call.ID}
			if err := input.AgentJournal.Append(record); err != nil {
				return fmt.Errorf("%w: save tool intent: %w", errToolJournal, err)
			}
			return nil
		},
		Start: func(target string) error {
			record := base
			record.RecordID, record.Kind = operationID+"-start", journal.KindStart
			record.Start = &journal.Start{Tool: call.Name, Target: target}
			if err := input.AgentJournal.Append(record); err != nil {
				return fmt.Errorf("%w: save tool start: %w", errToolJournal, err)
			}
			started = true
			return nil
		},
	}
	result, err := a.executor.ExecuteScopedWithMutationJournal(ctx, call, output, scope, hooks)
	if !started {
		return result, err
	}
	effect := journal.EffectUnknown
	success := err == nil && result.Status == tool.StatusSucceeded
	if success {
		effect = journal.EffectChanged
	}
	base.RecordID, base.Kind = operationID+"-outcome", journal.KindOutcome
	base.Outcome = &journal.Outcome{Effect: effect, Success: success, Message: string(result.Failure)}
	if saveErr := input.AgentJournal.Append(base); saveErr != nil {
		return result, errors.Join(err, fmt.Errorf("%w: save tool outcome for %s; effect uncertain: %w", errToolJournal, call.Name, saveErr))
	}
	if effect == journal.EffectUnknown {
		return result, errors.Join(err, fmt.Errorf("tool %s has an uncertain effect; inspect the workspace before continuing", call.Name))
	}
	return result, nil
}

package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
	"github.com/ckyong826/gocode/internal/tool"
)

var errToolJournal = errors.New("tool journal persistence failed")

func (a *Agent) executeTool(ctx context.Context, input ConversationInput, call provider.ToolCall, output func(context.Context, tool.OutputDelta), scope *tool.Scope) (tool.Outcome, contextengine.ToolResultMeta, error) {
	meta := contextengine.ToolResultMeta{
		ToolName:      call.Name,
		ArgumentsJSON: call.ArgumentsJSON,
	}
	if input.AgentJournal == nil {
		res, err := a.executor.ExecuteScoped(ctx, call, output, scope)
		return res, meta, err
	}
	operationID := rand.Text()
	base := journal.Record{
		FormatVersion: 2, SessionID: input.SessionID, TaskID: input.TaskID,
		AgentID: input.AgentID, OperationID: operationID,
	}
	started := false
	hooks := &tool.MutationJournalHooks{
		WithOrderLock: input.AgentJournal.WithOrderLock,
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
	meta.SideEffecting = started
	if !started {
		if !errors.Is(err, errToolJournal) && result.Status != "" {
			base.OperationID = ""
			base.RecordID, base.Kind = operationID+"-result", journal.KindToolResult
			base.Outcome = &journal.Outcome{
				ToolCallID: call.ID, Effect: journal.EffectNoChange, Success: result.Status == tool.StatusSucceeded,
				Message: string(result.Failure),
			}
			contentBytes := []byte(result.Content)
			if saveErr := input.AgentJournal.AppendOutcome(base, contentBytes); saveErr != nil {
				return result, meta, errors.Join(err, fmt.Errorf("%w: save tool result: %w", errToolJournal, saveErr))
			}
			meta.RecordID = base.RecordID
			meta.SourceSeq = input.AgentJournal.LastSequence()
			if len(contentBytes) > 0 {
				meta.ArtifactID = fmt.Sprintf("%x", sha256.Sum256(contentBytes))
				meta.ArtifactBytes = int64(len(contentBytes))
			}
		}
		return result, meta, err
	}
	effect := journal.EffectUnknown
	success := err == nil && result.Status == tool.StatusSucceeded
	if success {
		effect = journal.EffectCompleted
		if call.Name == "write" || call.Name == "edit" {
			effect = journal.EffectChanged
		}
	} else if err == nil && call.Name == "shell" && result.Failure == tool.FailureExit && result.ExitCode != nil && *result.ExitCode > 0 {
		// A nonzero process exit is a confirmed, unsuccessful execution.
		// It says nothing about whether the command changed the workspace.
		effect = journal.EffectCompleted
	} else if err == nil && (result.RejectedBeforeReplace || result.Failure == tool.FailureGuidance) && (call.Name == "write" || call.Name == "edit") {
		// The native operation stopped strictly before rename.
		effect = journal.EffectNoChange
	}
	base.RecordID, base.Kind = operationID+"-outcome", journal.KindOutcome
	base.Outcome = &journal.Outcome{Effect: effect, Success: success, Message: string(result.Failure), ToolCallID: call.ID}
	contentBytes := []byte(result.Content)
	if saveErr := input.AgentJournal.AppendOutcome(base, contentBytes); saveErr != nil {
		return result, meta, errors.Join(err, fmt.Errorf("%w: save tool outcome for %s; effect uncertain: %w", errToolJournal, call.Name, saveErr))
	}
	meta.RecordID = base.RecordID
	meta.SourceSeq = input.AgentJournal.LastSequence()
	if len(contentBytes) > 0 {
		meta.ArtifactID = fmt.Sprintf("%x", sha256.Sum256(contentBytes))
		meta.ArtifactBytes = int64(len(contentBytes))
	}
	if effect == journal.EffectUnknown {
		return result, meta, errors.Join(err, fmt.Errorf("tool %s has an uncertain effect; inspect the workspace before continuing", call.Name))
	}
	return result, meta, nil
}

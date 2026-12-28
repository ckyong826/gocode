package journal

import (
	"os"
	"slices"
)

// OperationRecord summarizes a durable tool operation or read-only result for
// explicit resume classification and reconciliation.
type OperationRecord struct {
	OperationID string
	RecordID    string
	Sequence    int64
	SessionID   string
	TaskID      string
	AgentID     string
	Kind        RecordKind
	Tool        string
	Target      string
	ToolCallID  string
	Effect      Effect
	Success     bool
	Message     string
	ArtifactID  string
	ReadOnly    bool
}

// OperationsForSession returns all durable operation lifecycles (intent/start/outcome)
// and read-only tool results recorded for sessionID+agentID in sequence order.
func (j *Journal) OperationsForSession(sessionID, agentID string) ([]OperationRecord, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.blocked {
		return nil, errJournalBlocked
	}
	if j.file == nil {
		return nil, os.ErrClosed
	}
	byOp := make(map[string]*OperationRecord)
	var order []string
	var readOnly []OperationRecord

	for _, entry := range j.recordOrder {
		if entry.scope.SessionID != sessionID || entry.scope.AgentID != agentID {
			continue
		}
		switch entry.kind {
		case KindIntent, KindStart, KindOutcome, KindToolResult:
		default:
			continue
		}
		rec, err := j.readIndexedRecord(entry.id)
		if err != nil {
			return nil, err
		}
		if rec.Kind == KindToolResult && rec.Outcome != nil {
			readOnly = append(readOnly, OperationRecord{
				RecordID:   rec.RecordID,
				Sequence:   rec.Sequence,
				SessionID:  rec.SessionID,
				TaskID:     rec.TaskID,
				AgentID:    rec.AgentID,
				Kind:       rec.Kind,
				ToolCallID: rec.Outcome.ToolCallID,
				Effect:     rec.Outcome.Effect,
				Success:    rec.Outcome.Success,
				Message:    rec.Outcome.Message,
				ArtifactID: rec.Outcome.ArtifactID,
				ReadOnly:   true,
			})
			continue
		}
		if rec.OperationID == "" {
			continue
		}
		op, ok := byOp[rec.OperationID]
		if !ok {
			op = &OperationRecord{
				OperationID: rec.OperationID,
				SessionID:   rec.SessionID,
				TaskID:      rec.TaskID,
				AgentID:     rec.AgentID,
			}
			byOp[rec.OperationID] = op
			order = append(order, rec.OperationID)
		}
		op.RecordID = rec.RecordID
		op.Sequence = rec.Sequence
		op.Kind = rec.Kind
		if rec.Intent != nil {
			op.Tool = rec.Intent.Tool
			op.Target = rec.Intent.Target
			op.ToolCallID = rec.Intent.ToolCallID
		}
		if rec.Start != nil {
			if rec.Start.Tool != "" {
				op.Tool = rec.Start.Tool
			}
			if rec.Start.Target != "" {
				op.Target = rec.Start.Target
			}
		}
		if rec.Outcome != nil {
			op.Effect = rec.Outcome.Effect
			op.Success = rec.Outcome.Success
			op.Message = rec.Outcome.Message
			op.ArtifactID = rec.Outcome.ArtifactID
			if rec.Outcome.ToolCallID != "" {
				op.ToolCallID = rec.Outcome.ToolCallID
			}
		}
	}

	out := make([]OperationRecord, 0, len(order)+len(readOnly))
	for _, id := range order {
		out = append(out, *byOp[id])
	}
	out = append(out, readOnly...)
	slices.SortFunc(out, func(a, b OperationRecord) int {
		if a.Sequence < b.Sequence {
			return -1
		}
		if a.Sequence > b.Sequence {
			return 1
		}
		return 0
	})
	return out, nil
}

// HasLegacyUnknownEffects reports whether any migrated legacy v1 record noted unknown effects.
func (j *Journal) HasLegacyUnknownEffects() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.legacyUnknownEffects
}

// HasRecoveryDamage reports whether torn-tail or damaged evidence was repaired in this journal.
func (j *Journal) HasRecoveryDamage() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.recoveryDamage
}

// LatestAcceptedInputSequence returns the highest sequence number of any
// accepted_input record for sessionID+agentID (for atomic completion vs acceptance).
func (j *Journal) LatestAcceptedInputSequence(sessionID, agentID string) int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	var maxSeq int64
	for _, entry := range j.recordOrder {
		if entry.kind == KindAcceptedInput && entry.scope.SessionID == sessionID && entry.scope.AgentID == agentID && entry.seq > maxSeq {
			maxSeq = entry.seq
		}
	}
	return maxSeq
}

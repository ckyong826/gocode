package contextengine

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

// OperationClass distinguishes every operation interruption and completion state
// during explicit /resume and reconciliation.
type OperationClass string

const (
	ClassNoStart             OperationClass = "no_start"
	ClassCompleted           OperationClass = "completed"
	ClassFailed              OperationClass = "failed"
	ClassCancelled           OperationClass = "cancelled"
	ClassReadOnlyInterrupted OperationClass = "read_only_interrupted"
	ClassUnknownStart        OperationClass = "unknown_durable_start"
	ClassUnknownLegacy       OperationClass = "unknown_legacy"
	ClassUnknownDamaged      OperationClass = "unknown_damaged"
)

type ClassifiedOperation struct {
	OperationID           string
	RecordID              string
	Tool                  string
	Target                string
	ToolCallID            string
	Class                 OperationClass
	ClosedStaleAuth       bool
	Reconciled            bool
	ReconciliationNote    string
	RequiresFreshApproval bool
	NeedsUserPause        bool
}

// ReconciliationObserver inspects the real current workspace for an unknown
// operation WITHOUT executing side-effecting tools. Return resolved=true only
// when the workspace state conclusively determines what happened.
type ReconciliationObserver func(op ClassifiedOperation) (note string, resolved bool)

// ResumeState holds the full explicit continuation state restored by /resume
// after refreshing real environment, instructions, permissions, and measurements.
type ResumeState struct {
	Projection            *ReplayedProjection
	Tasks                 []journal.TaskState
	SnapshotRebuilt       bool
	Operations            []ClassifiedOperation
	Budget                *journal.BudgetSnapshot
	PendingSchedules      []journal.CompactionSchedule
	ClosedStaleAuths      []string
	RequiresFreshApproval []string
	NeedsUserPause        bool
	PauseReasons          []string
	RefreshedInstructions string
	RefreshedTokens       int
	NoExactlyOnceNotice   string
}

const noExactlyOnceDisclaimer = "No exactly-once external effect guarantee; inspect workspace effects before retrying uncertain operations."

// ResumeSession restores the latest valid projection revision plus later events,
// persistent tasks (rebuilding stale/missing/ahead snapshots), budget ledger,
// pending schedules, and classified operations. It refreshes instructions and
// measurements, closes stale authorizations, reconciles unknown effects against
// the current environment, and never replays historical tool calls.
func ResumeSession(
	j *journal.Journal,
	budgetJournal *journal.Journal,
	scope journal.RecordScope,
	freshInstructions string,
	tools []provider.ToolDefinition,
	backend provider.Provider,
	observer ReconciliationObserver,
) (*ResumeState, error) {
	if j == nil || !scope.Valid() {
		return nil, errors.New("valid journal and scope are required to resume")
	}
	replayed, err := ReplayFromJournal(j, scope, freshInstructions)
	if err != nil {
		return nil, err
	}
	snap, rebuilt, err := j.LoadTaskSnapshot()
	if err != nil {
		return nil, err
	}
	tasks := make([]journal.TaskState, 0, len(snap.Tasks))
	for _, t := range j.Tasks() {
		tasks = append(tasks, t)
	}

	rawOps, err := j.OperationsForSession(scope.SessionID, scope.AgentID)
	if err != nil {
		return nil, err
	}

	state := &ResumeState{
		Projection:            replayed,
		Tasks:                 tasks,
		SnapshotRebuilt:       rebuilt,
		PendingSchedules:      replayed.PendingSchedules,
		RefreshedInstructions: freshInstructions,
		NoExactlyOnceNotice:   noExactlyOnceDisclaimer,
	}

	if budgetJournal != nil {
		bs := budgetJournal.BudgetSnapshot()
		state.Budget = &bs
	}

	// Classify every recorded operation and reconcile unknown effects.
	for _, op := range rawOps {
		classified := classifyOperation(op)
		switch classified.Class {
		case ClassNoStart:
			// Intact intent-only: no external effect started; close stale authorization and replan.
			classified.ClosedStaleAuth = true
			state.ClosedStaleAuths = append(state.ClosedStaleAuths, classified.OperationID)
		case ClassReadOnlyInterrupted:
			classified.ClosedStaleAuth = true
			state.ClosedStaleAuths = append(state.ClosedStaleAuths, classified.RecordID)
		case ClassUnknownStart:
			classified.ClosedStaleAuth = true
			classified.RequiresFreshApproval = true
			state.ClosedStaleAuths = append(state.ClosedStaleAuths, classified.OperationID)
			state.RequiresFreshApproval = append(state.RequiresFreshApproval, classified.OperationID)
			if observer != nil {
				note, resolved := observer(classified)
				classified.ReconciliationNote = note
				classified.Reconciled = resolved
			}
			if !classified.Reconciled {
				classified.NeedsUserPause = true
				state.NeedsUserPause = true
				state.PauseReasons = append(state.PauseReasons,
					fmt.Sprintf("operation %s (%s %s) has undetermined external effect; pause for user reconciliation",
						classified.OperationID, nonEmpty(classified.Tool, "tool"), classified.Target))
			}
		}
		state.Operations = append(state.Operations, classified)
	}

	// Account for interrupted legacy v1 migration unknown effects.
	if j.HasLegacyUnknownEffects() {
		legOp := ClassifiedOperation{
			OperationID:           "legacy-v1-unknown",
			Class:                 ClassUnknownLegacy,
			RequiresFreshApproval: true,
			NeedsUserPause:        true,
			ReconciliationNote:    "interrupted legacy v1 session has no trustworthy per-tool start or outcome",
		}
		if observer != nil {
			if note, resolved := observer(legOp); resolved {
				legOp.Reconciled = true
				legOp.NeedsUserPause = false
				legOp.ReconciliationNote = note
			}
		}
		state.Operations = append(state.Operations, legOp)
		state.RequiresFreshApproval = append(state.RequiresFreshApproval, legOp.OperationID)
		if legOp.NeedsUserPause {
			state.NeedsUserPause = true
			state.PauseReasons = append(state.PauseReasons, "legacy v1 interruption has unknown workspace effects")
		}
	}

	// Account for torn-tail / damaged journal recovery evidence.
	if j.HasRecoveryDamage() {
		dmgOp := ClassifiedOperation{
			OperationID:           "journal-damaged-tail",
			Class:                 ClassUnknownDamaged,
			RequiresFreshApproval: true,
			NeedsUserPause:        true,
			ReconciliationNote:    "truncated/damaged tail was repaired; verify recent workspace effects",
		}
		if observer != nil {
			if note, resolved := observer(dmgOp); resolved {
				dmgOp.Reconciled = true
				dmgOp.NeedsUserPause = false
				dmgOp.ReconciliationNote = note
			}
		}
		state.Operations = append(state.Operations, dmgOp)
		state.RequiresFreshApproval = append(state.RequiresFreshApproval, dmgOp.OperationID)
		if dmgOp.NeedsUserPause {
			state.NeedsUserPause = true
			state.PauseReasons = append(state.PauseReasons, "damaged journal tail repaired; confirm workspace before retrying")
		}
	}

	// Refresh measurements against the reconstructed active projection.
	msgs := buildMessages(replayed.Snapshot.Items)
	if len(msgs) > 0 {
		_, tok, mErr := measureRequestEstimate(provider.CompletionRequest{
			Messages: msgs,
			Tools:    tools,
		}, backend)
		if mErr == nil {
			state.RefreshedTokens = tok
		}
	}
	return state, nil
}

func classifyOperation(op journal.OperationRecord) ClassifiedOperation {
	c := ClassifiedOperation{
		OperationID: op.OperationID,
		RecordID:    op.RecordID,
		Tool:        op.Tool,
		Target:      op.Target,
		ToolCallID:  op.ToolCallID,
	}
	if op.ReadOnly {
		if strings.Contains(strings.ToLower(op.Message), "cancel") {
			c.Class = ClassReadOnlyInterrupted
		} else if op.Success {
			c.Class = ClassCompleted
		} else {
			c.Class = ClassFailed
		}
		return c
	}
	switch op.Kind {
	case journal.KindIntent:
		c.Class = ClassNoStart
	case journal.KindStart:
		c.Class = ClassUnknownStart
	case journal.KindOutcome:
		switch op.Effect {
		case journal.EffectUnknown:
			c.Class = ClassUnknownStart
		case journal.EffectChanged, journal.EffectCompleted:
			if op.Success {
				c.Class = ClassCompleted
			} else {
				c.Class = ClassFailed
			}
		case journal.EffectNoChange:
			if strings.Contains(strings.ToLower(op.Message), "cancel") {
				c.Class = ClassCancelled
			} else if op.Success {
				c.Class = ClassCompleted
			} else {
				c.Class = ClassFailed
			}
		default:
			c.Class = ClassUnknownStart
		}
	default:
		c.Class = ClassUnknownDamaged
	}
	return c
}

// NeedsFreshApproval reports whether retrying opID requires explicit fresh user
// approval even if the current permission mode would normally auto-allow.
func (r *ResumeState) NeedsFreshApproval(opID string) bool {
	for _, id := range r.RequiresFreshApproval {
		if id == opID {
			return true
		}
	}
	return false
}

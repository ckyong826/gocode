package contextengine

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/ckyong826/gocode/internal/session/journal"
)

// RecoverableStopError is the deterministic L4 terminal stop report.
// Context rollback is never external undo; no user rollback command is exposed.
type RecoverableStopError struct {
	TaskStatus          string
	UnknownEffects      []string
	FailedChecks        []string
	EvidenceIDs         []string
	PendingInstructions []string
	ResumeOptions       []string
	Handover            string
	Floor               int
	Headroom            int
	HardBudget          int
}

func (e *RecoverableStopError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "recoverable stop (L4): %s (floor=%d headroom=%d hard=%d)", e.TaskStatus, e.Floor, e.Headroom, e.HardBudget)
	if len(e.UnknownEffects) > 0 {
		fmt.Fprintf(&b, "; unknown_effects=%s", strings.Join(e.UnknownEffects, ","))
	}
	if len(e.FailedChecks) > 0 {
		fmt.Fprintf(&b, "; failed_checks=%s", strings.Join(e.FailedChecks, "; "))
	}
	if len(e.EvidenceIDs) > 0 {
		fmt.Fprintf(&b, "; evidence=%s", strings.Join(e.EvidenceIDs, ","))
	}
	if len(e.ResumeOptions) > 0 {
		fmt.Fprintf(&b, "; resume=%s", strings.Join(e.ResumeOptions, " | "))
	}
	return b.String()
}

// BuildRecoverableStop constructs a deterministic L4 recoverable stop report
// and optionally generates at most ONE bounded handover (<= 1024 output tokens,
// charged to BudgetHandover).
func (e *Engine) BuildRecoverableStop(ctx context.Context, failedChecks, pendingInstructions []string, generateHandover bool) *RecoverableStopError {
	floor, _ := e.MeasureFloor()
	h := Headroom(e.budget.Hard)

	var unknowns []string
	if e.agentJournal != nil {
		unknowns = e.agentJournal.UncertainOperations()
	}

	evSet := make(map[string]bool)
	evidenceIDs := pinnedArtifactIDs(e.items)
	for _, id := range evidenceIDs {
		evSet[id] = true
	}
	for _, item := range e.items {
		id := item.ArtifactID
		if id == "" {
			id = item.RecoveryRef
			if e.agentJournal != nil {
				if _, ok := e.agentJournal.Lookup(e.scope, id); !ok {
					continue
				}
			}
		}
		if id != "" && !evSet[id] {
			evSet[id] = true
			evidenceIDs = append(evidenceIDs, id)
		}
	}
	sort.Strings(evidenceIDs)

	status := fmt.Sprintf("stopped at projection revision %d (cursor %d)", e.projectionRev, e.sourceCursor)
	if len(unknowns) > 0 {
		status = fmt.Sprintf("blocked with %d uncertain operation(s) at revision %d", len(unknowns), e.projectionRev)
	}

	resumeOptions := []string{
		"inspect workspace effects before continuing (context reduction never undoes external changes)",
		"start a fresh session with /new or reduce prompt/instructions size",
	}
	if len(unknowns) > 0 {
		resumeOptions = append(resumeOptions, "reconcile uncertain tool operations before resuming")
	}
	if len(evidenceIDs) > 0 {
		resumeOptions = append(resumeOptions, "inspect saved evidence via authorized journal lookup")
	}

	stop := &RecoverableStopError{
		TaskStatus:          status,
		UnknownEffects:      unknowns,
		FailedChecks:        failedChecks,
		EvidenceIDs:         evidenceIDs,
		PendingInstructions: pendingInstructions,
		ResumeOptions:       resumeOptions,
		Floor:               floor,
		Headroom:            h,
		HardBudget:          e.budget.Hard,
	}

	// Optional ONE admitted handover (<= 1024 tokens, charged to BudgetHandover).
	if (generateHandover || e.allowHandover) && !e.handoverEmitted && e.backend != nil && ctx.Err() == nil {
		e.handoverEmitted = true
		maxOut := clampOutputTokens(MaxHandoverOutputTokens, e.caps)
		var prompt strings.Builder
		prompt.WriteString("Produce a brief recoverable handover note (no tool calls). State current progress, blockers, and next verification step.\n")
		prompt.WriteString("Status: " + status + "\n")
		if len(failedChecks) > 0 {
			prompt.WriteString("Failed checks: " + strings.Join(failedChecks, "; ") + "\n")
		}
		if len(evidenceIDs) > 0 {
			prompt.WriteString("Evidence IDs: " + strings.Join(evidenceIDs, ", ") + "\n")
		}
		dummyOutcome := CompactionOutcome{}
		if text, err := e.runBoundedAuxiliaryCall(ctx, prompt.String(), maxOut, journal.BudgetHandover, &dummyOutcome, false); err == nil {
			stop.Handover = text
		}
	}

	return stop
}

package contextengine_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/session/journal"
)

// R05, R10, R17: Simple todo -> explicit promotion -> no downgrade; unresolved
// original instructions survive pause/archive/reassign/reopen; late clarification
// invalidates stale review; complex completion gate rejects stale/incomplete/concurrent
// inputs; controlled protection release preserves durable originals.
func TestR05_R10_R17_TaskContinuityGatesAndProtectionRelease(t *testing.T) {
	j, _ := openTestJournal(t)
	scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "s1:main"}

	// Persist original accepted input BEFORE associating with a task!
	if err := j.Append(journal.Record{
		FormatVersion: 2, RecordID: "in-orig", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindAcceptedInput, Input: &journal.Input{Text: "ORIGINAL_REQUIREMENT_VERBATIM"},
	}); err != nil {
		t.Fatal(err)
	}
	// Persist one valid evidence outcome record.
	if err := j.AppendOutcome(journal.Record{
		FormatVersion: 2, RecordID: "ev-test-pass", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind:    journal.KindToolResult,
		Outcome: &journal.Outcome{ToolCallID: "c-test", Effect: journal.EffectNoChange, Success: true},
	}, []byte("go test PASS")); err != nil {
		t.Fatal(err)
	}

	svc := contextengine.NewTaskService(j, scope)

	// 1. Lightweight simple todo -> check promotion criteria -> promote -> cannot downgrade.
	simple, err := svc.CreateSimple("task-alpha", "Refactor auth module", []string{"in-orig"})
	if err != nil || simple.Mode != journal.TaskModeSimple {
		t.Fatalf("CreateSimple: %+v err=%v", simple, err)
	}
	if contextengine.ShouldPromote(simple, false, false) {
		t.Fatal("single-item simple todo should not auto-promote without criteria")
	}
	if !contextengine.ShouldPromote(simple, true, false) {
		t.Fatal("cross-run verification should trigger promotion")
	}
	promoted, err := svc.Promote("task-alpha", "prom-1")
	if err != nil || promoted.Mode != journal.TaskModePersistent {
		t.Fatalf("Promote failed: %+v err=%v", promoted, err)
	}
	if err := svc.Downgrade("task-alpha"); !errors.Is(err, journal.ErrCannotDowngradeTask) {
		t.Fatalf("expected ErrCannotDowngradeTask, got %v", err)
	}

	// 2. Add work items, acceptance criteria, and a conflict; archive & reopen -> original text restored!
	updated, err := svc.Update("task-alpha", "upd-items", promoted.Revision, func(st *journal.TaskState) error {
		st.AcceptanceCriteria = []string{"all unit tests pass"}
		st.WorkItems = []journal.TaskWorkItem{{ID: "w1", Title: "edit code", Status: "done"}, {ID: "w2", Title: "run tests", Status: "in_progress"}}
		st.Conflicts = []journal.TaskConflict{{ID: "cf1", Summary: "timeout ambiguity", Resolved: false}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	archived, err := svc.Archive("task-alpha")
	if err != nil || archived.Status != journal.TaskStatusArchived || len(archived.UnresolvedInputIDs) != 1 {
		t.Fatalf("archive must preserve unresolved links: %+v err=%v", archived, err)
	}
	reopened, err := svc.Reopen("task-alpha")
	if err != nil || reopened.OriginalMessages["in-orig"] != "ORIGINAL_REQUIREMENT_VERBATIM" {
		t.Fatalf("reopen failed to restore verbatim original text: %+v err=%v", reopened, err)
	}

	// 3. Reopening a task whose original input ref is missing MUST stop for reconciliation!
	if _, err := svc.Create("create-broken", journal.TaskState{
		ID: "task-missing-orig", Objective: "Broken orig", OriginalMsgRefs: []string{"nonexistent-input"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reopen("task-missing-orig"); !errors.Is(err, contextengine.ErrReopenReconciliationRequired) {
		t.Fatalf("expected ErrReopenReconciliationRequired, got %v", err)
	}

	// 4. Deterministic complex completion gate rejects incomplete work items, unresolved conflict, missing model review!
	cur, _ := svc.Read("task-alpha")
	if _, err := svc.Complete(contextengine.CompletionCheck{
		TaskID:                cur.ID,
		ExpectedRevision:      cur.Revision,
		ExpectedGeneration:    cur.Generation,
		ExpectedInputRevision: cur.InputRevision,
		ModelReviewed:         false,
	}); err == nil {
		t.Fatal("complex completion must reject unreviewed / incomplete / conflicted task")
	} else {
		var inc *contextengine.IncompleteCompletionError
		if !errors.As(err, &inc) || len(inc.Reasons) < 3 {
			t.Fatalf("expected detailed IncompleteCompletionError, got %v", err)
		}
	}

	// 5. Resolve work item + conflict, then simulate a LATE CLARIFICATION -> invalidates prior review!
	cur, err = svc.Update("task-alpha", "upd-resolve", cur.Revision, func(st *journal.TaskState) error {
		st.WorkItems[1].Status = "done"
		st.Conflicts[0].Resolved = true
		st.Conflicts[0].Resolution = "use 30s default"
		st.Verification.Status = "passed"
		st.Verification.ModelReviewed = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	staleInputRev := cur.InputRevision

	// Append late accepted input & link clarification.
	if err := j.Append(journal.Record{
		FormatVersion: 2, RecordID: "in-late", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindAcceptedInput, Input: &journal.Input{Text: "LATE_CLARIFICATION_VERBATIM"},
	}); err != nil {
		t.Fatal(err)
	}
	obsSeqBeforeLate := j.LastSequence() - 1
	cur, err = svc.LinkClarification("task-alpha", "in-late", "also support IPv6")
	if err != nil || cur.Verification.Status != "stale" || cur.Verification.ModelReviewed {
		t.Fatalf("late clarification must invalidate prior review: %+v err=%v", cur.Verification, err)
	}

	// Stale InputRevision rejected!
	if _, err := svc.Complete(contextengine.CompletionCheck{
		TaskID:                cur.ID,
		ExpectedRevision:      cur.Revision,
		ExpectedGeneration:    cur.Generation,
		ExpectedInputRevision: staleInputRev,
		ModelReviewed:         true,
		EvidenceRefs:          []string{"ev-test-pass"},
	}); err == nil {
		t.Fatal("stale InputRevision completion must be rejected")
	}

	// Atomic completion vs acceptance: newer accepted input sequence than ObservedInputSeq -> ErrStaleCompletionReplan!
	if _, err := svc.Complete(contextengine.CompletionCheck{
		TaskID:                cur.ID,
		ExpectedRevision:      cur.Revision,
		ExpectedGeneration:    cur.Generation,
		ExpectedInputRevision: cur.InputRevision,
		ObservedInputSeq:      obsSeqBeforeLate,
		ModelReviewed:         true,
		EvidenceRefs:          []string{"ev-test-pass"},
	}); !errors.Is(err, contextengine.ErrStaleCompletionReplan) {
		t.Fatalf("expected ErrStaleCompletionReplan, got %v", err)
	}

	// Cancellation / undrained inputs rejected!
	if _, err := svc.Complete(contextengine.CompletionCheck{
		TaskID:          cur.ID,
		Cancelled:       true,
		UndrainedInputs: []string{"pending-1"},
	}); !errors.Is(err, contextengine.ErrUndrainedInputs) {
		t.Fatalf("expected ErrUndrainedInputs, got %v", err)
	}

	// Fabricated evidence ref rejected!
	if _, err := svc.Complete(contextengine.CompletionCheck{
		TaskID:                cur.ID,
		ExpectedRevision:      cur.Revision,
		ExpectedGeneration:    cur.Generation,
		ExpectedInputRevision: cur.InputRevision,
		ObservedInputSeq:      j.LastSequence(),
		ModelReviewed:         true,
		EvidenceRefs:          []string{"fabricated-ref"},
	}); err == nil {
		t.Fatal("fabricated evidence ref must be rejected")
	}

	// 6. Valid verified completion succeeds & enables controlled protection release in Engine!
	doneTask, err := svc.Complete(contextengine.CompletionCheck{
		TaskID:                cur.ID,
		ExpectedRevision:      cur.Revision,
		ExpectedGeneration:    cur.Generation,
		ExpectedInputRevision: cur.InputRevision,
		ObservedInputSeq:      j.LastSequence(),
		ModelReviewed:         true,
		EvidenceRefs:          []string{"ev-test-pass"},
		Summary:               "Verified auth refactor and IPv6 support",
	})
	if err != nil || doneTask.Status != journal.TaskStatusCompleted || len(doneTask.UnresolvedInputIDs) != 0 {
		t.Fatalf("verified completion failed: %+v err=%v", doneTask, err)
	}
	// Verify Engine.ReleaseTaskProtection releases ProtectionHard ONLY after verified completion,
	// while durable original input record remains intact in journal!
	e, err := contextengine.New(contextengine.Input{
		SessionID:    scope.SessionID,
		TaskID:       "orig", // sets prompt RecoveryRef = "input-orig" -> let's test explicit ReleaseTaskProtection
		AgentID:      scope.AgentID,
		Prompt:       "ORIGINAL_REQUIREMENT_VERBATIM",
		AgentJournal: j,
	}, &scripted.Provider{})
	if err != nil {
		t.Fatal(err)
	}
	// Re-link in a new closed task matching "input-orig" to verify exact release + preservation!
	if err := j.Append(journal.Record{
		FormatVersion: 2, RecordID: "input-orig", SessionID: scope.SessionID, TaskID: "orig", AgentID: scope.AgentID,
		Kind: journal.KindAcceptedInput, Input: &journal.Input{Text: "ORIGINAL_REQUIREMENT_VERBATIM"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create("c-close-test", journal.TaskState{
		ID: "task-close", Objective: "User closure test", OriginalMsgRefs: []string{"input-orig"},
	}); err != nil {
		t.Fatal(err)
	}
	// Cannot release while open!
	if _, err := e.ReleaseTaskProtection("task-close", svc); err == nil {
		t.Fatal("must not release protection for open task")
	}
	if _, err := svc.CloseByUser("task-close", "superseded by new requirement"); err != nil {
		t.Fatal(err)
	}
	released, err := e.ReleaseTaskProtection("task-close", svc)
	if err != nil || released != 1 {
		t.Fatalf("expected 1 released item after explicit user closure, got released=%d err=%v", released, err)
	}
	// Durable original record in journal MUST still exist!
	if origText, err := j.ReadAcceptedInput(scope.SessionID, scope.AgentID, "input-orig"); err != nil || origText != "ORIGINAL_REQUIREMENT_VERBATIM" {
		t.Fatalf("durable original input must remain preserved in journal: %q err=%v", origText, err)
	}
	_ = updated
}

// R02, R11, R14, R18: Explicit /resume restores revision + later events + tasks +
// operations + budget + schedules; refreshes instructions & measurements;
// distinguishes all operation classes; closes stale auth; requires fresh approval
// on uncertain retries; pauses for user if undetermined; never replays tools.
func TestR02_R11_R14_R18_ExplicitResumeAndOperationReconciliation(t *testing.T) {
	j, _ := openTestJournal(t)
	b, _ := openTestBudget(t, 50000, map[journal.BudgetCategory]int{journal.BudgetOrdinary: 10})
	scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "s1:main"}

	// Seed accepted input, persistent task, budget charge, pending schedule,
	// and operations covering: no_start (intent-only), completed, failed, cancelled,
	// read_only_interrupted, unknown_durable_start, legacy unknown, and recovery damage!
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "in-1", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindAcceptedInput, Input: &journal.Input{Text: "Run deployment checks"},
	})
	_ = b.Append(journal.Record{
		FormatVersion: 2, RecordID: "b1-res", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindBudget, Budget: &journal.Budget{ChargeID: "ch1", Category: journal.BudgetOrdinary, ReservedTokens: 400},
	})
	svc := contextengine.NewTaskService(j, scope)
	_, err := svc.Create("c-t1", journal.TaskState{ID: "t-deploy", Objective: "Deploy safely", OriginalMsgRefs: []string{"in-1"}})
	if err != nil {
		t.Fatal(err)
	}
	// 1. Intact no-start (intent only).
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "op-nostart-i", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		OperationID: "op-nostart", Kind: journal.KindIntent, Intent: &journal.Intent{Tool: "write", Target: "a.txt"},
	})
	// 2. Completed op.
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "op-ok-i", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		OperationID: "op-ok", Kind: journal.KindIntent, Intent: &journal.Intent{Tool: "edit", Target: "b.txt"},
	})
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "op-ok-s", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		OperationID: "op-ok", Kind: journal.KindStart, Start: &journal.Start{Tool: "edit", Target: "b.txt"},
	})
	_ = j.AppendOutcome(journal.Record{
		FormatVersion: 2, RecordID: "op-ok-o", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		OperationID: "op-ok", Kind: journal.KindOutcome, Outcome: &journal.Outcome{Effect: journal.EffectChanged, Success: true},
	}, []byte("edited"))
	// 3. Cancelled op (EffectNoChange + cancelled).
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "op-can-i", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		OperationID: "op-can", Kind: journal.KindIntent, Intent: &journal.Intent{Tool: "write", Target: "c.txt"},
	})
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "op-can-s", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		OperationID: "op-can", Kind: journal.KindStart, Start: &journal.Start{Tool: "write", Target: "c.txt"},
	})
	_ = j.AppendOutcome(journal.Record{
		FormatVersion: 2, RecordID: "op-can-o", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		OperationID: "op-can", Kind: journal.KindOutcome, Outcome: &journal.Outcome{Effect: journal.EffectNoChange, Success: false, Message: "cancelled"},
	}, nil)
	// 4. Read-only interrupted.
	_ = j.AppendOutcome(journal.Record{
		FormatVersion: 2, RecordID: "ro-cancel", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindToolResult, Outcome: &journal.Outcome{ToolCallID: "c-ro", Effect: journal.EffectNoChange, Success: false, Message: "cancelled"},
	}, nil)
	// 5. Unknown durable start (Start with no Outcome).
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "op-unk-i", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		OperationID: "op-unk", Kind: journal.KindIntent, Intent: &journal.Intent{Tool: "shell", Target: "deploy.sh"},
	})
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "op-unk-s", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		OperationID: "op-unk", Kind: journal.KindStart, Start: &journal.Start{Tool: "shell", Target: "deploy.sh"},
	})
	// 6. Legacy unknown + recovery damage records.
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "leg-1", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindLegacy, Legacy: &journal.Legacy{SourceDigest: strings.Repeat("a", 64), UnknownEffects: true},
	})
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "recov-1", Kind: journal.KindRecovery, Recovery: &journal.Recovery{TruncatedBytes: 12, LastValidOffset: 100},
	})

	// Resume WITHOUT resolving op-unk -> must pause for user & demand fresh approval!
	resume, err := contextengine.ResumeSession(j, b, scope, "FRESH_GUIDANCE_V3", nil, &scripted.Provider{}, nil)
	if err != nil {
		t.Fatalf("ResumeSession failed: %v", err)
	}
	if len(resume.Tasks) != 1 || resume.Tasks[0].ID != "t-deploy" {
		t.Fatalf("tasks not restored: %+v", resume.Tasks)
	}
	if resume.Budget == nil || resume.Budget.Used != 400 || resume.Budget.UnsettledCount != 1 {
		t.Fatalf("budget state not restored: %+v", resume.Budget)
	}
	if !resume.NeedsUserPause || !resume.NeedsFreshApproval("op-unk") || !strings.Contains(resume.NoExactlyOnceNotice, "No exactly-once") {
		t.Fatalf("expected user pause + fresh approval + disclaimer: %+v", resume)
	}
	classes := make(map[contextengine.OperationClass]bool)
	for _, op := range resume.Operations {
		classes[op.Class] = true
	}
	for _, want := range []contextengine.OperationClass{
		contextengine.ClassNoStart,
		contextengine.ClassCompleted,
		contextengine.ClassCancelled,
		contextengine.ClassReadOnlyInterrupted,
		contextengine.ClassUnknownStart,
		contextengine.ClassUnknownLegacy,
		contextengine.ClassUnknownDamaged,
	} {
		if !classes[want] {
			t.Fatalf("missing classified operation class %q in %+v", want, resume.Operations)
		}
	}
	if resume.RefreshedInstructions != "FRESH_GUIDANCE_V3" || resume.RefreshedTokens <= 0 {
		t.Fatalf("instructions/measurements not refreshed: %+v", resume)
	}
}

// R09, R15, R16: Portable provider/model migration at safe boundary preserves
// originals/tasks/evidence/summaries/episode counters/root budget; strips
// incompatible opaque state; keeps old valid state on failure; new budget
// allowance does not reset unresolved episode counters.
func TestR09_R15_R16_PortableProviderModelMigration(t *testing.T) {
	j, _ := openTestJournal(t)
	b, _ := openTestBudget(t, 50000, map[journal.BudgetCategory]int{journal.BudgetOrdinary: 10})
	scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "s1:main"}

	srcProvider := &profileAdapter{
		profile: provider.Capabilities{Dialect: "deepseek", Model: "deepseek-reasoner", Window: 64000, Generation: 4096, RequiresToolReasoning: true},
	}
	hist := []provider.Message{
		provider.UserMessage("ORIGINAL_PROMPT_1"),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
			{Kind: provider.ContentReasoning, Text: "PRIVATE_DEEPSEEK_REASONING"},
			{Kind: provider.ContentText, Text: "Answer 1"},
		}},
	}
	e, err := contextengine.New(contextengine.Input{
		SessionID:     scope.SessionID,
		TaskID:        scope.TaskID,
		AgentID:       scope.AgentID,
		Instructions:  "OLD_GUIDANCE",
		History:       hist,
		Prompt:        "ORIGINAL_PROMPT_2",
		AgentJournal:  j,
		BudgetJournal: b,
	}, srcProvider)
	if err != nil {
		t.Fatal(err)
	}
	// Seed a durable no-progress episode counter (NoProgressCycles=1) and a budget charge.
	_ = b.Append(journal.Record{
		FormatVersion: 2, RecordID: "ch1-res", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindBudget, Budget: &journal.Budget{ChargeID: "ch1", ReservedTokens: 500},
	})
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "ep-np", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindCompactionEpisode,
		CompactionEpisode: &journal.CompactionEpisode{
			EpisodeID: "ep1", Level: "L2_generic", Status: journal.CompactionNoBenefit, NoProgressCycles: 1,
		},
	})
	// Re-open engine so NoProgressCycles=1 is loaded into e.
	e, err = contextengine.New(contextengine.Input{
		SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Instructions: "OLD_GUIDANCE", History: hist, Prompt: "ORIGINAL_PROMPT_2",
		AgentJournal: j, BudgetJournal: b,
	}, srcProvider)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Failing migration (destination window way too tiny) MUST preserve old valid state!
	tinyDest := &profileAdapter{
		profile: provider.Capabilities{Dialect: "openai", Model: "tiny-model", Window: 400, Generation: 100},
	}
	if _, err := e.SwitchProviderModel(context.Background(), tinyDest, 0, "NEW_GUIDANCE", nil, nil); err == nil {
		t.Fatal("expected migration to tiny destination window to fail")
	}
	// Confirm old valid state (instructions + Hard budget) remained completely intact!
	if e.Diagnostics().Budget.Hard != 64000-4096-contextengine.InputTokenMargin {
		t.Fatalf("failed migration mutated previous valid budget: %+v", e.Diagnostics().Budget)
	}

	// 2. Valid migration to OpenAI model strips DeepSeek reasoning, preserves originals,
	// refreshes guidance, recounts destination budget, AND preserves NoProgressCycles & root budget!
	destProvider := &profileAdapter{
		profile: provider.Capabilities{Dialect: "openai", Model: "gpt-5", Window: 128000, Generation: 8000},
	}
	incompatHandle := &protocol.ContinuationHandle{
		Provider: "deepseek", Model: "deepseek-reasoner", Dialect: "deepseek", Reference: "opaque-ds-1", LogicalTurn: 2,
	}
	report, err := e.SwitchProviderModel(context.Background(), destProvider, 0, "FRESH_OPENAI_GUIDANCE", nil, incompatHandle)
	if err != nil {
		t.Fatalf("portable switch failed: %v", err)
	}
	if report.PreservedOriginals != 2 || report.StrippedOpaqueBlocks != 1 || report.KeptCompatibleContinuation {
		t.Fatalf("unexpected switch report: %+v", report)
	}
	if report.DestinationBudget.Hard != 128000-8000-contextengine.InputTokenMargin {
		t.Fatalf("destination budget not recounted: %+v", report.DestinationBudget)
	}
	if report.EpisodeNoProgressCycles != 1 {
		t.Fatalf("episode NoProgressCycles reset on switch: %+v", report)
	}
	// Granting a new run allowance does NOT reset unresolved episode counters or existing budget usage!
	if err := b.AddBudgetAllowance("extra-run", 10000, nil); err != nil {
		t.Fatal(err)
	}
	if b.BudgetSnapshot().Used != 500 || e.Diagnostics().NoProgressCycles != 1 {
		t.Fatalf("allowance reset budget usage or episode counter: budget=%+v diag=%+v", b.BudgetSnapshot(), e.Diagnostics())
	}
	// Verify guidance was refreshed and both originals remain verbatim.
	var sawGuidance, sawP1, sawP2 bool
	for _, it := range e.Items() {
		txt := it.Message.Content[0].Text
		if it.Kind == contextengine.ItemPolicy && txt == "FRESH_OPENAI_GUIDANCE" {
			sawGuidance = true
		}
		if it.Kind == contextengine.ItemUserInput && txt == "ORIGINAL_PROMPT_1" {
			sawP1 = true
		}
		if it.Kind == contextengine.ItemUserInput && txt == "ORIGINAL_PROMPT_2" {
			sawP2 = true
		}
		for _, blk := range it.Message.Content {
			if blk.Kind == provider.ContentReasoning {
				t.Fatal("incompatible reasoning leaked across provider switch")
			}
		}
	}
	if !sawGuidance || !sawP1 || !sawP2 {
		t.Fatalf("missing refreshed guidance or verbatim originals: g=%v p1=%v p2=%v", sawGuidance, sawP1, sawP2)
	}
}

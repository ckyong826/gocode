package contextengine_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

type stubNativeCompactor struct {
	calls int
	fn    func(ctx context.Context, req contextengine.CompactionRequest) (contextengine.CompactionCandidate, error)
}

func (s *stubNativeCompactor) Compact(ctx context.Context, req contextengine.CompactionRequest) (contextengine.CompactionCandidate, error) {
	s.calls++
	return s.fn(ctx, req)
}

type stubVerifier struct {
	calls int
	err   error
}

func (s *stubVerifier) Verify(_ context.Context, _ contextengine.CompactionRequest, _ contextengine.CompactionCandidate) error {
	s.calls++
	return s.err
}

type syncFailFile struct {
	journal.File
	failSync bool
}

func (f *syncFailFile) Sync() error {
	if f.failSync {
		f.failSync = false
		return errors.New("injected sync failure")
	}
	return f.File.Sync()
}

func openJournalForTest(t *testing.T, sessionID string) *journal.Journal {
	t.Helper()
	j, err := journal.Open(journal.Options{
		Dir:       filepath.Join(t.TempDir(), "v2"),
		Workspace: t.TempDir(),
		SessionID: sessionID,
		AgentID:   "agent-root",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j
}

func TestL0DedupSupersedeOffloadAndL1Reclaim(t *testing.T) {
	j := openJournalForTest(t, "sess-l0")
	proj := contextengine.NewProjection(j)

	uRec, err := j.AcceptUserInput("task-1", "Inspect large.log and keep this requirement.")
	if err != nil {
		t.Fatal(err)
	}
	if err := proj.Append(contextengine.Item{
		ID:          uRec.RecordID,
		Origin:      protocol.OriginUser,
		RecoveryRef: uRec.RecordID,
		Protection:  contextengine.ProtectionHard,
		SourceSeq:   uRec.Sequence,
		Message:     provider.UserMessage(uRec.Prompt),
	}); err != nil {
		t.Fatal(err)
	}

	budget := contextengine.Budget{Drain: 100, Pressure: 200, Critical: 300, Hard: 400}
	red, err := contextengine.NewReducer(contextengine.ReducerConfig{
		Projection:       proj,
		Journal:          j,
		Budget:           budget,
		OffloadThreshold: 256,
		PreviewBytes:     64,
		RecentRetention:  1,
	})
	if err != nil {
		t.Fatal(err)
	}

	// First oversized read is offloaded to durable artifact with truncation disclosure.
	large := strings.Repeat("log-line\n", 100)
	res1, item1, err := red.ApplyL0ToolResult("item-1", "c1", "read:large.log", large, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !item1.Offloaded || !item1.Truncated || item1.ArtifactID == "" || !strings.Contains(res1.Content, "truncated=true") {
		t.Fatalf("expected L0 offload with disclosure, got %+v %q", item1, res1.Content)
	}
	if err := proj.Append(item1); err != nil {
		t.Fatal(err)
	}

	// Unchanged reread without forceFresh is deduplicated.
	res2, item2, err := red.ApplyL0ToolResult("item-2", "c2", "read:large.log", large, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res2.Content, "L0 deduplicated") || item2.RecoveryRef != "item-1" {
		t.Fatalf("expected L0 dedup, got %+v %q", item2, res2.Content)
	}
	if err := proj.Append(item2); err != nil {
		t.Fatal(err)
	}

	// Verify authorized artifact recovery still returns exact original payload.
	gotRaw, err := j.GetArtifact(journal.AuthScope{SessionID: "sess-l0", AgentID: "agent-root"}, item1.ArtifactID)
	if err != nil || string(gotRaw) != large {
		t.Fatalf("offloaded artifact recovery mismatch: err=%v len=%d", err, len(gotRaw))
	}

	// L1 reclaims older offloaded item toward drain while retaining recent item-2 and hard user prompt.
	l1, err := red.ReclaimL1()
	if err != nil {
		t.Fatal(err)
	}
	if l1.Status != contextengine.StatusCompleted || l1.Reclaimed != 1 || l1.AfterBytes >= l1.BeforeBytes {
		t.Fatalf("unexpected L1 result: %+v", l1)
	}

	// Immediate second L1 without projection change is suppressed.
	l1Again, err := red.ReclaimL1()
	if err != nil || l1Again.Status != contextengine.StatusNoBenefit {
		t.Fatalf("expected L1 no-benefit suppression, got %+v %v", l1Again, err)
	}
}

func TestL2ExclusiveSchedulerStripsReasoningAndCapsGenerations(t *testing.T) {
	j := openJournalForTest(t, "sess-l2")
	proj := contextengine.NewProjection(j)

	uRec, err := j.AcceptUserInput("task-1", "Original user goal verbatim.")
	if err != nil {
		t.Fatal(err)
	}
	if err := proj.Append(contextengine.Item{
		ID:          uRec.RecordID,
		Origin:      protocol.OriginUser,
		RecoveryRef: uRec.RecordID,
		Protection:  contextengine.ProtectionHard,
		SourceSeq:   uRec.Sequence,
		Message:     provider.UserMessage(uRec.Prompt),
	}); err != nil {
		t.Fatal(err)
	}

	// Add bulky assistant message with private reasoning that must never reach generic fallback.
	if err := proj.Append(contextengine.Item{
		ID:          "asst-1",
		Origin:      protocol.OriginModel,
		RecoveryRef: "asst-1",
		Protection:  contextengine.ProtectionNone,
		SourceSeq:   uRec.Sequence + 1,
		Message: provider.Message{
			Role: provider.RoleAssistant,
			Content: []provider.ContentBlock{
				{Kind: provider.ContentReasoning, Text: "PRIVATE-REASONING-SECRET"},
				{Kind: provider.ContentText, Text: strings.Repeat("verbose analysis ", 120)},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	sawReasoning := false
	attempts := 0
	red, err := contextengine.NewReducer(contextengine.ReducerConfig{
		Projection: proj,
		Journal:    j,
		Budget:     contextengine.Budget{Drain: 1000, Pressure: 1400, Critical: 1700, Hard: 2000},
		GenericFallback: func(_ context.Context, req contextengine.CompactionRequest) (contextengine.CompactionCandidate, error) {
			attempts++
			for _, m := range req.Messages {
				for _, b := range m.Content {
					if b.Kind == provider.ContentReasoning || strings.Contains(b.Text, "PRIVATE-REASONING-SECRET") {
						sawReasoning = true
					}
				}
			}
			// First attempt returns malformed candidate; second succeeds.
			if attempts == 1 {
				return contextengine.CompactionCandidate{Malformed: true}, nil
			}
			return contextengine.CompactionCandidate{
				Summary:      "Concise anchored summary.",
				CoveredRefs:  req.SourceRefs,
				OutputTokens: 24,
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mixed compaction + other tool batch must be rejected with one outcome each.
	accepted, _, rejected := red.ScheduleModelToolBatch([]provider.ToolCall{
		{ID: "c1", Name: contextengine.CompactionToolName, ArgumentsJSON: "{}"},
		{ID: "c2", Name: "read", ArgumentsJSON: `{"path":"a.go"}`},
	}, "focus")
	if accepted || len(rejected) != 2 || rejected[0].CallID != "c1" || rejected[1].CallID != "c2" {
		t.Fatalf("mixed batch was not rejected cleanly: accepted=%v rejected=%+v", accepted, rejected)
	}

	// Exclusive call schedules and coalesces with a manual schedule.
	accepted, receipt, _ := red.ScheduleModelToolBatch([]provider.ToolCall{
		{ID: "c3", Name: contextengine.CompactionToolName, ArgumentsJSON: "{}"},
	}, "focus area")
	if !accepted || receipt.Status != contextengine.StatusScheduled {
		t.Fatalf("exclusive compaction call not scheduled: %+v", receipt)
	}
	red.ScheduleCompaction(contextengine.TriggerManual, "updated focus", "")
	if len(red.PendingScheduleIDs()) != 2 {
		t.Fatalf("schedules not coalesced: %v", red.PendingScheduleIDs())
	}

	res, err := red.RunL2(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != contextengine.StatusCompleted || len(res.SatisfiedIDs) != 2 || attempts != 2 || sawReasoning {
		t.Fatalf("L2 result=%+v attempts=%d sawReasoning=%v", res, attempts, sawReasoning)
	}

	// Hard-protected original user prompt must still be present verbatim.
	foundOriginal := false
	for _, it := range proj.Items() {
		if it.ID == uRec.RecordID && it.Message.Content[0].Text == "Original user goal verbatim." {
			foundOriginal = true
		}
	}
	if !foundOriginal {
		t.Fatal("L2 compaction dropped or altered verbatim protected user text")
	}

	// Diagnostics should format cleanly for /context.
	diagText, err := red.FormatContextDiagnostics()
	if err != nil || !strings.Contains(diagText, "completed") || !strings.Contains(diagText, "Floor:") {
		t.Fatalf("unexpected diagnostics: %q %v", diagText, err)
	}
}

func TestL2NativeGatingMaxGenerationsAndVerifierCannotOverride(t *testing.T) {
	j := openJournalForTest(t, "sess-l2-gates")
	proj := contextengine.NewProjection(j)
	_ = proj.Append(contextengine.Item{
		ID:          "u1",
		Origin:      protocol.OriginUser,
		RecoveryRef: "u1",
		Protection:  contextengine.ProtectionHard,
		Message:     provider.UserMessage("keep"),
	})
	_ = proj.Append(contextengine.Item{
		ID:          "m1",
		Origin:      protocol.OriginModel,
		RecoveryRef: "m1",
		Message: provider.Message{
			Role:    provider.RoleAssistant,
			Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("history ", 120)}},
		},
	})

	native := &stubNativeCompactor{
		fn: func(_ context.Context, req contextengine.CompactionRequest) (contextengine.CompactionCandidate, error) {
			return contextengine.CompactionCandidate{Summary: "native", CoveredRefs: req.SourceRefs, Native: true}, nil
		},
	}
	verifier := &stubVerifier{err: nil}
	fallbackCalls := 0
	red, err := contextengine.NewReducer(contextengine.ReducerConfig{
		Projection:      proj,
		Journal:         j,
		Budget:          contextengine.Budget{Drain: 500, Pressure: 700, Critical: 850, Hard: 1000},
		Capabilities:    provider.Capabilities{CanCompact: false},
		NativeCompactor: native,
		Verifier:        verifier,
		GenericFallback: func(_ context.Context, _ contextengine.CompactionRequest) (contextengine.CompactionCandidate, error) {
			fallbackCalls++
			// Structurally invalid: cites unknown ref; verifier must never override.
			return contextengine.CompactionCandidate{Summary: "bad", CoveredRefs: []string{"unknown-ref"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := red.RunL2(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != contextengine.StatusFailed {
		t.Fatalf("expected StatusFailed, got %+v", res)
	}
	if native.calls != 0 {
		t.Fatalf("native compactor called despite CanCompact=false: %d", native.calls)
	}
	if fallbackCalls != contextengine.MaxSemanticGenerations {
		t.Fatalf("expected %d fallback attempts, got %d", contextengine.MaxSemanticGenerations, fallbackCalls)
	}
	if verifier.calls != 0 {
		t.Fatalf("verifier should not run on structurally invalid candidates, got %d calls", verifier.calls)
	}
}

func TestL2NoProgressEscalationSurvivesReopen(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "v2"), t.TempDir()
	j, err := journal.Open(journal.Options{
		Dir:       dir,
		Workspace: root,
		SessionID: "sess-noprog",
		AgentID:   "agent-root",
	})
	if err != nil {
		t.Fatal(err)
	}
	proj := contextengine.NewProjection(j)
	_ = proj.Append(contextengine.Item{
		ID:          "u1",
		Origin:      protocol.OriginUser,
		RecoveryRef: "u1",
		Protection:  contextengine.ProtectionHard,
		Message:     provider.UserMessage("only hard protected"),
	})
	red, err := contextengine.NewReducer(contextengine.ReducerConfig{
		Projection: proj,
		Journal:    j,
		Budget:     contextengine.Budget{Drain: 500, Pressure: 700, Critical: 850, Hard: 1000},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Two no-progress cycles (no non-protected history to compact).
	for range 2 {
		if _, err := red.RunL2(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen journal and build a fresh Reducer: 2-cycle counter must persist.
	reopened, err := journal.Open(journal.Options{
		Dir:       dir,
		Workspace: root,
		SessionID: "sess-noprog",
		AgentID:   "agent-root",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	proj2 := contextengine.NewProjection(reopened)
	_ = proj2.Append(contextengine.Item{
		ID:          "u1",
		Origin:      protocol.OriginUser,
		RecoveryRef: "u1",
		Protection:  contextengine.ProtectionHard,
		Message:     provider.UserMessage("only hard protected"),
	})
	_ = proj2.Append(contextengine.Item{
		ID:          "m1",
		Origin:      protocol.OriginModel,
		RecoveryRef: "m1",
		Message:     provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("x", 400)}}},
	})
	called := false
	red2, err := contextengine.NewReducer(contextengine.ReducerConfig{
		Projection: proj2,
		Journal:    reopened,
		Budget:     contextengine.Budget{Drain: 500, Pressure: 700, Critical: 850, Hard: 1000},
		GenericFallback: func(_ context.Context, req contextengine.CompactionRequest) (contextengine.CompactionCandidate, error) {
			called = true
			return contextengine.CompactionCandidate{Summary: "ok", CoveredRefs: req.SourceRefs}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := red2.RunL2(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if called || res.Status != contextengine.StatusNoBenefit || !strings.Contains(res.Warning, "escalating to L3") {
		t.Fatalf("expected persisted escalation after reopen, got called=%v res=%+v", called, res)
	}
}

func TestProjectionCompetingBaseFreezeAndCursorReplay(t *testing.T) {
	j := openJournalForTest(t, "sess-replay")
	proj := contextengine.NewProjection(j)

	r1, err := j.AcceptUserInput("task-1", "first input")
	if err != nil {
		t.Fatal(err)
	}
	if err := proj.Append(contextengine.Item{
		ID:          r1.RecordID,
		Origin:      protocol.OriginUser,
		RecoveryRef: r1.RecordID,
		Protection:  contextengine.ProtectionHard,
		SourceSeq:   r1.Sequence,
		Message:     provider.UserMessage(r1.Prompt),
	}); err != nil {
		t.Fatal(err)
	}

	// Competing base revision must fail.
	err = proj.Commit(contextengine.ProjectionCommit{
		BaseRevision: proj.Revision() - 1,
		Revision:     proj.Revision() + 1,
		SourceCursor: proj.SourceCursor(),
		Items:        proj.Items(),
	})
	if !errors.Is(err, contextengine.ErrCompetingBase) {
		t.Fatalf("expected ErrCompetingBase, got %v", err)
	}

	// Dropping hard-protected user text must fail.
	err = proj.Commit(contextengine.ProjectionCommit{
		BaseRevision: proj.Revision(),
		Revision:     proj.Revision() + 1,
		SourceCursor: proj.SourceCursor(),
		Items:        nil,
	})
	if !errors.Is(err, contextengine.ErrHardProtectionDrop) {
		t.Fatalf("expected ErrHardProtectionDrop, got %v", err)
	}

	// Replay input arriving after sourceCursor, deduplicating already-seen IDs.
	r2, err := j.AcceptUserInput("task-1", "arrived during reduction")
	if err != nil {
		t.Fatal(err)
	}
	if err := proj.ReplayAfterCursor([]journal.Record{r1, r2, r2}); err != nil {
		t.Fatal(err)
	}
	if len(proj.Items()) != 2 || proj.Items()[1].Message.Content[0].Text != "arrived during reduction" {
		t.Fatalf("cursor replay failed: %+v", proj.Items())
	}

	// Sync failure during Commit must freeze the projection until reopen.
	j.WrapFile(func(f journal.File) journal.File {
		return &syncFailFile{File: f, failSync: true}
	})
	err = proj.Commit(contextengine.ProjectionCommit{
		BaseRevision: proj.Revision(),
		Revision:     proj.Revision() + 1,
		SourceCursor: proj.SourceCursor(),
		Items:        proj.Items(),
		Reason:       "sync failure test",
	})
	if !errors.Is(err, contextengine.ErrProjectionFrozen) || !proj.Frozen() {
		t.Fatalf("expected frozen projection on sync failure, got err=%v frozen=%v", err, proj.Frozen())
	}
}

func TestFloorHeadroomL3AndL4RecoverableStop(t *testing.T) {
	budget := contextengine.Budget{Drain: 500, Pressure: 700, Critical: 850, Hard: 1000}
	if got := contextengine.Headroom(budget.Hard); got != 50 {
		t.Fatalf("headroom = %d, want 50", got)
	}

	// Floor >= critical with F+H <= B allows one inference with warning.
	act, _ := contextengine.EvaluatePressure(920, 880, budget)
	if act != contextengine.ActionWarnSingleInference {
		t.Fatalf("expected ActionWarnSingleInference, got %s", act)
	}
	// Floor + headroom > B forces L4 recoverable stop.
	act, _ = contextengine.EvaluatePressure(960, 960, budget)
	if act != contextengine.ActionL4Stop {
		t.Fatalf("expected ActionL4Stop, got %s", act)
	}

	j := openJournalForTest(t, "sess-l3l4")
	proj := contextengine.NewProjection(j)
	uRec, err := j.AcceptUserInput("task-1", "Keep verbatim")
	if err != nil {
		t.Fatal(err)
	}
	if err := proj.Append(contextengine.Item{
		ID:          uRec.RecordID,
		Origin:      protocol.OriginUser,
		RecoveryRef: uRec.RecordID,
		Protection:  contextengine.ProtectionHard,
		SourceSeq:   uRec.Sequence,
		Message:     provider.UserMessage(uRec.Prompt),
	}); err != nil {
		t.Fatal(err)
	}
	if err := proj.Append(contextengine.Item{
		ID:          "ordinary-1",
		Origin:      protocol.OriginModel,
		RecoveryRef: "ordinary-1",
		Protection:  contextengine.ProtectionNone,
		SourceSeq:   uRec.Sequence + 1,
		Message: provider.Message{
			Role:    provider.RoleAssistant,
			Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("filler ", 200)}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	red, err := contextengine.NewReducer(contextengine.ReducerConfig{
		Projection: proj,
		Journal:    j,
		Budget:     budget,
	})
	if err != nil {
		t.Fatal(err)
	}

	l3, err := red.ReconstructL3("verifying tests", nil, []string{"file a.go clean"})
	if err != nil || l3.Status != contextengine.StatusCompleted || l3.AfterBytes >= l3.BeforeBytes {
		t.Fatalf("L3 reconstruction failed: %+v %v", l3, err)
	}

	// Second L3 when nothing left to shrink must return StatusNoBenefit and suppress repeats.
	l3NoBen, err := red.ReconstructL3("verifying tests", nil, []string{"file a.go clean"})
	if err != nil || l3NoBen.Status != contextengine.StatusNoBenefit {
		t.Fatalf("expected L3 no-benefit, got %+v %v", l3NoBen, err)
	}

	stop := red.BuildRecoverableStop("paused at floor", []string{"budget"}, []string{"review diff"}, "compact handover")
	if stop.TaskStatus != "paused at floor" || len(stop.ResumeOptions) == 0 || stop.HandoverSummary != "compact handover" {
		t.Fatalf("unexpected L4 recoverable stop: %+v", stop)
	}
}

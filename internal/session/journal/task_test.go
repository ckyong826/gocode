package journal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskUpdatedStreamIdempotencyRevisionsHandoverAndSnapshotRebuild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()

	owner := RecordScope{SessionID: "s1", TaskID: "t-parent", AgentID: "s1:main"}
	other := RecordScope{SessionID: "s2", TaskID: "t-other", AgentID: "s2:main"}

	u1 := TaskUpdate{
		UpdateID:         "u-create-1",
		ExpectedRevision: 0,
		Task: TaskState{
			ID:                 "task-1",
			OwnerSessionID:     owner.SessionID,
			OwnerAgentID:       owner.AgentID,
			Mode:               TaskModePersistent,
			Status:             TaskStatusOpen,
			Revision:           1,
			Generation:         1,
			InputRevision:      1,
			Objective:          "Implement persistent tasks",
			OriginalMsgRefs:    []string{"in-1"},
			UnresolvedInputIDs: []string{"in-1"},
		},
	}
	if err := j.AppendTaskUpdate(owner, "rec-task-1", u1); err != nil {
		t.Fatalf("create task failed: %v", err)
	}
	// Exact duplicate UpdateID is idempotent.
	if err := j.AppendTaskUpdate(owner, "rec-task-1-dup", u1); err != nil {
		t.Fatalf("idempotent retry failed: %v", err)
	}
	// Same UpdateID with different payload fails closed.
	badDup := u1
	badDup.Task.Objective = "tampered"
	if err := j.AppendTaskUpdate(owner, "rec-task-1-bad", badDup); !errors.Is(err, ErrTaskUpdateConflict) {
		t.Fatalf("expected ErrTaskUpdateConflict, got %v", err)
	}
	// Competing ExpectedRevision fails closed.
	stale := u1
	stale.UpdateID = "u-stale"
	stale.ExpectedRevision = 0
	stale.Task.Revision = 1
	if err := j.AppendTaskUpdate(owner, "rec-task-stale", stale); !errors.Is(err, ErrTaskRevisionConflict) {
		t.Fatalf("expected ErrTaskRevisionConflict, got %v", err)
	}
	// Second writer without handover link is rejected.
	hijack := TaskUpdate{
		UpdateID:         "u-hijack",
		ExpectedRevision: 1,
		Task:             u1.Task,
	}
	hijack.Task.OwnerSessionID = other.SessionID
	hijack.Task.OwnerAgentID = other.AgentID
	hijack.Task.Revision = 2
	if err := j.AppendTaskUpdate(other, "rec-hijack", hijack); !errors.Is(err, ErrTaskOwnerMismatch) {
		t.Fatalf("expected ErrTaskOwnerMismatch without handover, got %v", err)
	}
	// Explicit cross-session handover succeeds and transfers single-writer ownership!
	handover := hijack
	handover.UpdateID = "u-handover"
	handover.Task.HandoverFrom = owner.SessionID + ":" + owner.AgentID
	if err := j.AppendTaskUpdate(other, "rec-handover", handover); err != nil {
		t.Fatalf("explicit handover failed: %v", err)
	}
	// Old owner can no longer write after handover!
	oldWrite := TaskUpdate{
		UpdateID:         "u-old-owner",
		ExpectedRevision: 2,
		Task:             u1.Task,
	}
	oldWrite.Task.Revision = 3
	if err := j.AppendTaskUpdate(owner, "rec-old-write", oldWrite); !errors.Is(err, ErrTaskOwnerMismatch) {
		t.Fatalf("old owner allowed after handover: %v", err)
	}

	// Replaceable snapshot: missing -> rebuilt, valid -> loaded without rebuild,
	// stale -> rebuilt, ahead -> rebuilt!
	snap, rebuilt, err := j.LoadTaskSnapshot()
	if err != nil || !rebuilt || len(snap.Tasks) != 1 {
		t.Fatalf("missing snapshot: rebuilt=%v len=%d err=%v", rebuilt, len(snap.Tasks), err)
	}
	snap, rebuilt, err = j.LoadTaskSnapshot()
	if err != nil || rebuilt || snap.Tasks["task-1"].Revision != 2 {
		t.Fatalf("valid snapshot should load cleanly: rebuilt=%v snap=%+v err=%v", rebuilt, snap, err)
	}
	// Corrupt snapshot to be "ahead" of authoritative journal sequence -> must rebuild!
	aheadSnap := snap
	aheadSnap.LastSequence = j.LastSequence() + 99
	aheadBytes, _ := json.Marshal(aheadSnap)
	if err := os.WriteFile(j.taskSnapshotPath(), aheadBytes, 0600); err != nil {
		t.Fatal(err)
	}
	snap, rebuilt, err = j.LoadTaskSnapshot()
	if err != nil || !rebuilt || snap.LastSequence != j.taskLastSeq {
		t.Fatalf("ahead snapshot must be rebuilt: rebuilt=%v seq=%d want=%d err=%v", rebuilt, snap.LastSequence, j.taskLastSeq, err)
	}
}

func TestBudgetAllowancePreservesCountersAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.jsonl")
	b, err := CreateBudgetWithLimits(path, 1000, map[BudgetCategory]int{BudgetOrdinary: 2})
	if err != nil {
		t.Fatal(err)
	}
	scope := RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "a1"}
	// Reserve 600 tokens and leave unsettled (unknown usage!).
	if err := b.Append(Record{
		FormatVersion: 2, RecordID: "c1-res", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: KindBudget, Budget: &Budget{ChargeID: "c1", Category: BudgetOrdinary, ReservedTokens: 600},
	}); err != nil {
		t.Fatal(err)
	}
	// Grant explicit additional allowance of +500 tokens and +1 ordinary call.
	if err := b.AddBudgetAllowance("allow-1", 500, map[BudgetCategory]int{BudgetOrdinary: 1}); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenBudget(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	snap := reopened.BudgetSnapshot()
	if snap.Limit != 1500 || snap.Used != 600 || snap.Remaining != 900 || snap.UnsettledCount != 1 || snap.CallLimits[BudgetOrdinary] != 3 || snap.Counts[BudgetOrdinary] != 1 {
		t.Fatalf("unexpected budget snapshot after allowance+reopen: %+v", snap)
	}
}

func TestHistorySearchAndPaginatedReadBoundsAndPrivacy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()

	parent := RecordScope{SessionID: "s1", TaskID: "t-parent", AgentID: "a-main"}
	child := RecordScope{SessionID: "s1", TaskID: "t-child", AgentID: "a-sub"}
	foreign := RecordScope{SessionID: "s-other", TaskID: "t-foreign", AgentID: "a-other"}

	for i := 0; i < 60; i++ {
		if err := j.AppendOutcome(Record{
			FormatVersion: 2, RecordID: fmt.Sprintf("hist-rec-%03d", i),
			SessionID: parent.SessionID, TaskID: parent.TaskID, AgentID: parent.AgentID,
			Kind:    KindToolResult,
			Outcome: &Outcome{ToolCallID: fmt.Sprintf("call-%d", i), Effect: EffectNoChange, Success: true, Message: "SECRET_INTERNAL_MSG"},
		}, []byte("SECRET_RAW_TOOL_OUTPUT")); err != nil {
			t.Fatal(err)
		}
	}
	// Child record and foreign record.
	if err := j.Append(Record{
		FormatVersion: 2, RecordID: "child-unique-rec",
		SessionID: child.SessionID, TaskID: child.TaskID, AgentID: child.AgentID,
		Kind: KindAcceptedInput, Input: &Input{Text: "SECRET_CHILD_PROMPT"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Record{
		FormatVersion: 2, RecordID: "foreign-unique-rec",
		SessionID: foreign.SessionID, TaskID: foreign.TaskID, AgentID: foreign.AgentID,
		Kind: KindAcceptedInput, Input: &Input{Text: "FOREIGN_PROMPT"},
	}); err != nil {
		t.Fatal(err)
	}

	// Cancellation respected immediately.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := j.HistorySearch(cancelledCtx, parent, HistorySearchQuery{Literal: "hist-rec"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Paginated read capped at 50 and <= 64 KiB; Historical=true; zero secret leakage!
	page1, next, err := j.HistoryRead(context.Background(), parent, nil, 0, 100)
	if err != nil || len(page1) != maxRecordPage || next == 0 {
		t.Fatalf("page1 len=%d next=%d err=%v", len(page1), next, err)
	}
	for _, entry := range page1 {
		if !entry.Provenance.Historical {
			t.Fatalf("historical provenance flag missing: %+v", entry.Provenance)
		}
	}
	raw, _ := json.Marshal(page1)
	if len(raw) > maxPortablePageBytes || bytes.Contains(raw, []byte("SECRET_")) {
		t.Fatalf("page1 exceeded 64KiB or leaked private data: bytes=%d", len(raw))
	}

	// Without explicit child authorization, child record is NOT visible.
	hits, _, err := j.HistorySearch(context.Background(), parent, HistorySearchQuery{Literal: "child-unique-rec"})
	if err != nil || len(hits) != 0 {
		t.Fatalf("child record leaked without explicit child authorization: %+v", hits)
	}
	// With explicit child authorization (same session), child record IS returned; foreign session is still excluded!
	hits, _, err = j.HistorySearch(context.Background(), parent, HistorySearchQuery{
		Literal:     "unique-rec",
		ChildScopes: []RecordScope{child, foreign},
	})
	if err != nil || len(hits) != 1 || hits[0].Provenance.RecordID != "child-unique-rec" {
		t.Fatalf("expected only authorized child record, got %+v err=%v", hits, err)
	}
	// Literal search NEVER matches private prompt/output fields!
	secretHits, _, err := j.HistorySearch(context.Background(), parent, HistorySearchQuery{Literal: "SECRET_"})
	if err != nil || len(secretHits) != 0 {
		t.Fatalf("literal search matched private fields: %+v", secretHits)
	}
	// Unauthorized scope returns zero hits and never discloses existence.
	if foreignHits, _, err := j.HistorySearch(context.Background(), RecordScope{"bad", "bad", "bad"}, HistorySearchQuery{Literal: "hist-rec"}); err != nil || len(foreignHits) != 0 || strings.Contains(fmt.Sprint(foreignHits), "hist-rec") {
		t.Fatalf("unauthorized search disclosed records: %+v", foreignHits)
	}
}

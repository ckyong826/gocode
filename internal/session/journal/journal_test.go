package journal_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session"
	"github.com/ckyong826/gocode/internal/session/journal"
)

type failingFile struct {
	journal.File
	failSync bool
}

func (f *failingFile) Sync() error {
	if f.failSync {
		f.failSync = false
		return errors.New("injected sync failure")
	}
	return f.File.Sync()
}

func openTestJournal(t *testing.T, dir, root, sessionID, agentID string, limits journal.Limits) *journal.Journal {
	t.Helper()
	now := time.Date(2026, 12, 17, 5, 0, 0, 0, time.UTC)
	j, err := journal.Open(journal.Options{
		Dir:       dir,
		Workspace: root,
		SessionID: sessionID,
		AgentID:   agentID,
		Limits:    limits,
		Clock: func() time.Time {
			now = now.Add(time.Second)
			return now
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestJournalReopenTornTailAndProtectedInput(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "v2"), t.TempDir()
	j := openTestJournal(t, dir, root, "sess-1", "agent-root", journal.DefaultLimits())
	rec, err := j.AcceptUserInput("task-1", "Keep this exact user requirement verbatim.")
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	f, err := os.OpenFile(j.LogPath(), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"version":2,"kind":`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openTestJournal(t, dir, root, "sess-1", "agent-root", journal.DefaultLimits())
	defer reopened.Close()

	protected := reopened.ProtectedUserInputs()
	if len(protected) != 1 || protected[0].RecordID != rec.RecordID || protected[0].Prompt != "Keep this exact user requirement verbatim." {
		t.Fatalf("protected inputs not preserved verbatim: %+v", protected)
	}
	view, err := reopened.Lookup(journal.AuthScope{SessionID: "sess-1", AgentID: "agent-root"}, rec.RecordID)
	if err != nil || view.Prompt != "Keep this exact user requirement verbatim." {
		t.Fatalf("indexed lookup failed after reopen: %+v %v", view, err)
	}
}

func TestJournalUnknownVersionFailsClosed(t *testing.T) {
	line := []byte(`{"version":99,"sequence":1,"record_id":"r1","session_id":"s1","agent_id":"a1","kind":"header","time":"2026-12-17T05:00:00Z","workspace":"/tmp"}`)
	if _, err := journal.DecodeRecord(line); !errors.Is(err, journal.ErrUnsupportedVersion) {
		t.Fatalf("expected ErrUnsupportedVersion, got %v", err)
	}
}

func TestJournalRootStorageQuotaAndMidFileCorruption(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "v2"), t.TempDir()
	limits := journal.DefaultLimits()
	limits.MaxArtifactBytes = 2048
	limits.ArtifactQuotaBytes = 4096
	limits.CleanupReserveBytes = 1024
	limits.AgentLogBytes = 4096
	limits.RootStorageBytes = 4096

	j := openTestJournal(t, dir, root, "sess-rootcap", "agent-root", limits)
	if _, err := j.PutArtifact("live", []byte(strings.Repeat("x", 2000))); err != nil {
		t.Fatal(err)
	}
	// Combined log + artifact + cleanup reserve exceeds 4096 root storage cap.
	if _, err := j.AcceptUserInput("task-1", strings.Repeat("y", 1500)); !errors.Is(err, journal.ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded at root storage cap, got %v", err)
	}
	logPath := j.LogPath()
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	// Inject a malformed mid-file line followed by newline; reopen must fail closed.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{corrupt-json}\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.Open(journal.Options{
		Dir:       dir,
		Workspace: root,
		SessionID: "sess-rootcap",
		AgentID:   "agent-root",
		Limits:    limits,
	}); !errors.Is(err, journal.ErrCorruptJournal) {
		t.Fatalf("expected ErrCorruptJournal on corrupt line, got %v", err)
	}
}

func TestOperationStartPreconditionsAndUncertainOutcome(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "v2"), t.TempDir()
	j := openTestJournal(t, dir, root, "sess-op", "agent-root", journal.DefaultLimits())
	defer j.Close()

	_, err := j.RecordOperationIntent(journal.OperationIntentRequest{
		TaskID:          "task-1",
		OperationID:     "op-1",
		ToolName:        "edit",
		ArgumentsJSON:   `{"path":"a.go"}`,
		GuidanceVersion: "g-v1",
		Generation:      1,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = j.RecordOperationStart(context.Background(), "op-1", journal.StartPrecondition{
		ExpectedGeneration:      1,
		ExpectedGuidanceVersion: "g-v2",
		ExpectedToolName:        "edit",
		ExpectedArgumentsJSON:   `{"path":"a.go"}`,
	})
	if !errors.Is(err, journal.ErrStaleOperation) {
		t.Fatalf("expected ErrStaleOperation, got %v", err)
	}

	_, err = j.RecordOperationStart(context.Background(), "op-1", journal.StartPrecondition{
		ExpectedGeneration:      1,
		ExpectedGuidanceVersion: "g-v1",
		ExpectedToolName:        "edit",
		ExpectedArgumentsJSON:   `{"path":"a.go"}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wrap the active file handle so no extra descriptor is leaked on Windows.
	j.WrapFile(func(f journal.File) journal.File {
		return &failingFile{File: f, failSync: true}
	})

	_, err = j.RecordOperationOutcome("op-1", journal.StateSucceeded, "", "wrote file")
	if !errors.Is(err, journal.ErrUncertainState) {
		t.Fatalf("expected ErrUncertainState on post-start persistence failure, got %v", err)
	}
	if !j.Uncertain() {
		t.Fatal("journal did not enter uncertain state")
	}
	uncertain := j.UncertainOperations()
	if len(uncertain) != 1 || uncertain[0] != "op-1" {
		t.Fatalf("unexpected uncertain ops: %v", uncertain)
	}
}

func TestPortableLookupSearchStripsReasoningAndHidesUnauthorized(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "v2"), t.TempDir()
	j := openTestJournal(t, dir, root, "sess-auth", "agent-root", journal.DefaultLimits())
	defer j.Close()

	rec, err := j.RecordAssistantResponse("task-1", provider.Message{
		Role: provider.RoleAssistant,
		Content: []provider.ContentBlock{
			{Kind: provider.ContentReasoning, Text: "private chain of thought secret-token"},
			{Kind: provider.ContentText, Text: "public answer"},
		},
	}, provider.FinishStop, provider.Usage{Known: true, InputTokens: 10, OutputTokens: 5})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := j.Lookup(journal.AuthScope{SessionID: "other", AgentID: "agent-root"}, rec.RecordID); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("unauthorized lookup leaked state: %v", err)
	}
	if _, err := j.Search(journal.AuthScope{SessionID: "other", AgentID: "agent-root"}, "public", 10, 4096); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("unauthorized search leaked state: %v", err)
	}

	view, err := j.Lookup(journal.AuthScope{SessionID: "sess-auth", AgentID: "agent-root"}, rec.RecordID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Message == nil || len(view.Message.Content) != 1 || view.Message.Content[0].Text != "public answer" {
		t.Fatalf("private reasoning leaked in portable view: %+v", view.Message)
	}

	// Private reasoning must not be searchable through portable search.
	scope := journal.AuthScope{SessionID: "sess-auth", AgentID: "agent-root"}
	secretHits, err := j.Search(scope, "secret-token", 10, 4096)
	if err != nil || len(secretHits.Hits) != 0 {
		t.Fatalf("private reasoning matched portable search: %+v %v", secretHits, err)
	}
	publicHits, err := j.Search(scope, "public answer", 10, 4096)
	if err != nil || len(publicHits.Hits) != 1 {
		t.Fatalf("portable search missed public answer: %+v %v", publicHits, err)
	}

	page, err := j.List(scope, 0, 64<<10)
	if err != nil || len(page.Items) < 2 {
		t.Fatalf("bounded pagination failed: %+v %v", page, err)
	}
}

func TestArtifactsQuotaPinningAndExpiration(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "v2"), t.TempDir()
	limits := journal.DefaultLimits()
	limits.MaxArtifactBytes = 1024
	limits.ArtifactQuotaBytes = 4096
	limits.CleanupReserveBytes = 2048

	j := openTestJournal(t, dir, root, "sess-art", "agent-root", limits)
	defer j.Close()
	scope := journal.AuthScope{SessionID: "sess-art", AgentID: "agent-root"}

	pinned, err := j.PutArtifact("live-task", []byte(strings.Repeat("a", 900)))
	if err != nil {
		t.Fatal(err)
	}
	ephemeral, err := j.PutArtifact("", []byte(strings.Repeat("b", 900)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.PutArtifact("", []byte(strings.Repeat("c", 900))); !errors.Is(err, journal.ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded preserving cleanup reserve, got %v", err)
	}

	removed, err := j.SweepArtifacts()
	if err != nil || removed != 1 {
		t.Fatalf("sweep removed=%d err=%v", removed, err)
	}
	if _, err := j.GetArtifact(scope, pinned.ID); err != nil {
		t.Fatalf("pinned artifact was reclaimed: %v", err)
	}
	if _, err := j.GetArtifact(scope, ephemeral.ID); !errors.Is(err, journal.ErrArtifactExpired) {
		t.Fatalf("expected ErrArtifactExpired for swept artifact, got %v", err)
	}
}

func TestMigrateV1ToV2IdempotentAndPreservesOriginal(t *testing.T) {
	base := t.TempDir()
	v1Dir := filepath.Join(base, "v1")
	v2Dir := filepath.Join(base, "v2")
	root := t.TempDir()

	s, err := session.Create(v1Dir, root)
	if err != nil {
		t.Fatal(err)
	}
	v1ID := s.ID()
	if err := s.Begin("first prompt"); err != nil {
		t.Fatal(err)
	}
	turn := []provider.Message{
		provider.UserMessage("first prompt"),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: "done"}}},
	}
	if err := s.Complete(turn, provider.Usage{Known: true, InputTokens: 20, OutputTokens: 8}); err != nil {
		t.Fatal(err)
	}
	if err := s.Begin("interrupted turn"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	first, err := journal.MigrateV1ToV2(v1Dir, v2Dir, root, v1ID, journal.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if !first.Interrupted || first.AlreadyMapped {
		t.Fatalf("unexpected first migration result: %+v", first)
	}

	second, err := journal.MigrateV1ToV2(v1Dir, v2Dir, root, v1ID, journal.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if !second.AlreadyMapped || second.V2SessionID != first.V2SessionID || second.AgentID != first.AgentID {
		t.Fatalf("retry was not idempotent: %+v vs %+v", second, first)
	}

	reopenedV1, err := session.Resume(v1Dir, root, v1ID)
	if err != nil {
		t.Fatalf("legacy v1 session damaged by migration: %v", err)
	}
	defer reopenedV1.Close()
	if !reopenedV1.Interrupted() || len(reopenedV1.History()) != 2 {
		t.Fatalf("legacy v1 history altered: interrupted=%v len=%d", reopenedV1.Interrupted(), len(reopenedV1.History()))
	}

	v2, err := journal.Open(journal.Options{
		Dir:       v2Dir,
		Workspace: root,
		SessionID: first.V2SessionID,
		AgentID:   first.AgentID,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer v2.Close()
	if !v2.Uncertain() {
		t.Fatal("migrated v2 journal did not mark legacy interrupted turn uncertain")
	}
}

func TestRootLedgerReservesReconcilesAndSurvivesRestart(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "v2"), t.TempDir()
	j := openTestJournal(t, dir, root, "sess-ledger", "agent-root", journal.DefaultLimits())
	limits := journal.LedgerLimits{
		TotalCeiling: 1000,
		MaxByCategory: map[journal.ChargeCategory]int{
			journal.ChargeSummary: 2,
		},
	}
	ledger, err := journal.NewRootLedger(j, limits)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reserve("chg-1", journal.ChargeOrdinary, 400); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reconcile("chg-1", 250, true); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reserve("chg-2", journal.ChargeSummary, 300); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reconcile("chg-2", 0, false); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reserve("chg-3", journal.ChargeSummary, 200); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Reserve("chg-4", journal.ChargeSummary, 100); !errors.Is(err, journal.ErrQuotaExceeded) {
		t.Fatalf("expected category quota failure, got %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openTestJournal(t, dir, root, "sess-ledger", "agent-root", journal.DefaultLimits())
	defer reopened.Close()
	restored, err := journal.NewRootLedger(reopened, limits)
	if err != nil {
		t.Fatal(err)
	}
	snap := restored.Snapshot()
	if snap.TotalCommitted != 750 || snap.Unresolved != 1 || snap.UnknownCharges != 1 || snap.Counts[journal.ChargeSummary] != 2 {
		t.Fatalf("ledger state lost across restart: %+v", snap)
	}
}

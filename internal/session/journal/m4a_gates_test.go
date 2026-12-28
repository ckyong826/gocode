package journal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type faultAppendFile struct {
	appendFile
	failWrite    error
	failSync     error
	failTruncate error
}

func (f *faultAppendFile) Write(p []byte) (int, error) {
	if f.failWrite != nil {
		return 0, f.failWrite
	}
	return f.appendFile.Write(p)
}

func (f *faultAppendFile) Sync() error {
	if f.failSync != nil {
		return f.failSync
	}
	return f.appendFile.Sync()
}

func (f *faultAppendFile) Truncate(size int64) error {
	if f.failTruncate != nil {
		return f.failTruncate
	}
	return f.appendFile.Truncate(size)
}

func TestFaultInjectableDiskFullAndUncertainSync(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()

	// 1. Recoverable write error (disk full) repairs cleanly and keeps journal unblocked.
	j.faultWrap = func(inner appendFile) appendFile {
		return &faultAppendFile{appendFile: inner, failWrite: errors.New("no space left on device")}
	}
	err = j.Append(Record{
		FormatVersion: 2, RecordID: "disk-full", SessionID: "s1", TaskID: "t1", AgentID: "a1",
		Kind: KindAcceptedInput, Input: &Input{Text: "hello"},
	})
	if err == nil || !strings.Contains(err.Error(), "no space left on device") {
		t.Fatalf("expected disk full error, got %v", err)
	}
	if j.IsBlocked() {
		t.Fatal("recoverable write failure should not freeze journal after clean truncate+sync")
	}

	// 2. Clean append succeeds once space returns.
	j.faultWrap = nil
	if err := j.Append(Record{
		FormatVersion: 2, RecordID: "ok-1", SessionID: "s1", TaskID: "t1", AgentID: "a1",
		Kind: KindAcceptedInput, Input: &Input{Text: "hello"},
	}); err != nil {
		t.Fatalf("expected clean append after recovery, got %v", err)
	}

	// 3. Uncertain sync (Sync fails AND repair Truncate fails) freezes journal until reopen.
	j.faultWrap = func(inner appendFile) appendFile {
		return &faultAppendFile{
			appendFile:   inner,
			failSync:     errors.New("io sync error"),
			failTruncate: errors.New("truncate error"),
		}
	}
	err = j.Append(Record{
		FormatVersion: 2, RecordID: "uncertain-2", SessionID: "s1", TaskID: "t1", AgentID: "a1",
		Kind: KindAcceptedInput, Input: &Input{Text: "second"},
	})
	if !errors.Is(err, errAppendUncertain) || !j.IsBlocked() {
		t.Fatalf("expected uncertain freeze, err=%v blocked=%v", err, j.IsBlocked())
	}
	// Further appends must fail closed while frozen.
	j.faultWrap = nil
	if err := j.Append(Record{
		FormatVersion: 2, RecordID: "after-freeze", SessionID: "s1", TaskID: "t1", AgentID: "a1",
		Kind: KindAcceptedInput, Input: &Input{Text: "third"},
	}); !errors.Is(err, errJournalBlocked) {
		t.Fatalf("expected errJournalBlocked, got %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen validates records on disk and recovers cleanly.
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen after uncertain sync failed: %v", err)
	}
	defer reopened.Close()
	if reopened.IsBlocked() {
		t.Fatal("reopened journal should not be blocked")
	}
}

func TestProjectionCommitBaseRevisionConflictAndArtifactRetirement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	scope := RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "a1"}

	// Store a > 512 KiB artifact (exercises 16 MiB artifact storage path).
	big := bytes.Repeat([]byte("A"), 700<<10)
	bigID, bigSize, err := j.StoreArtifact(big)
	if err != nil || bigSize != int64(len(big)) {
		t.Fatalf("StoreArtifact(700KiB): id=%s size=%d err=%v", bigID, bigSize, err)
	}
	// Reject > 16 MiB artifact.
	tooBig := make([]byte, maxArtifactBytes+1)
	if _, _, err := j.StoreArtifact(tooBig); err == nil {
		t.Fatal("expected >16MiB artifact rejection")
	}

	// Commit revision 1 pinning bigID.
	snap1 := []byte(`{"revision":1}`)
	if err := j.AppendProjectionCommit(Record{
		FormatVersion: 2, RecordID: "commit-1", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: KindProjectionCommit,
		ProjectionCommit: &ProjectionCommit{
			BaseRevision:    0,
			Revision:        1,
			SourceCursor:    0,
			PinnedArtifacts: []string{bigID},
		},
	}, snap1); err != nil {
		t.Fatalf("commit-1 failed: %v", err)
	}

	// Competing base revision (base=0 again) MUST fail closed.
	err = j.AppendProjectionCommit(Record{
		FormatVersion: 2, RecordID: "commit-conflict", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: KindProjectionCommit,
		ProjectionCommit: &ProjectionCommit{
			BaseRevision: 0,
			Revision:     2,
			SourceCursor: 1,
		},
	}, []byte(`{"revision":2}`))
	if !errors.Is(err, ErrBaseRevisionConflict) {
		t.Fatalf("expected ErrBaseRevisionConflict, got %v", err)
	}

	// Cannot retire bigID while pinned by revision 1.
	if err := j.RetireArtifacts(scope, "retire-pinned", []string{bigID}, "too early"); err == nil {
		t.Fatal("retired actively pinned artifact")
	}

	// Commit revision 2 that drops bigID from PinnedArtifacts.
	if err := j.AppendProjectionCommit(Record{
		FormatVersion: 2, RecordID: "commit-2", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: KindProjectionCommit,
		ProjectionCommit: &ProjectionCommit{
			BaseRevision: 1,
			Revision:     2,
			SourceCursor: j.LastSequence(),
		},
	}, []byte(`{"revision":2}`)); err != nil {
		t.Fatalf("commit-2 failed: %v", err)
	}

	// Now retire bigID explicitly.
	if err := j.RetireArtifacts(scope, "retire-1", []string{bigID}, "superseded by revision 2"); err != nil {
		t.Fatalf("RetireArtifacts failed: %v", err)
	}

	// Authorized caller gets explicit ErrArtifactExpired; unauthorized caller gets errRecordNotFound.
	if _, err := j.ReadPrivateArtifactByID(scope, bigID); !errors.Is(err, ErrArtifactExpired) {
		t.Fatalf("expected ErrArtifactExpired, got %v", err)
	}
	if _, err := j.ReadPrivateArtifactByID(RecordScope{"s1", "other", "a1"}, bigID); !errors.Is(err, errRecordNotFound) {
		t.Fatalf("unauthorized scope disclosed expired artifact: %v", err)
	}

	// Retired file is removed from disk, and reopening succeeds cleanly.
	if _, err := os.Stat(filepath.Join(path+".artifacts", bigID)); !os.IsNotExist(err) {
		t.Fatalf("retired artifact file still exists: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen after artifact expiration failed: %v", err)
	}
	defer reopened.Close()
	if _, err := reopened.ReadPrivateArtifactByID(scope, bigID); !errors.Is(err, ErrArtifactExpired) {
		t.Fatalf("expected ErrArtifactExpired after reopen, got %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Verify(path); err != nil {
		t.Fatalf("cleanup broke subsequent reopen: %v", err)
	}
}

func TestPublishStagedPreservesExistingDestination(t *testing.T) {
	dir := t.TempDir()
	source, target := filepath.Join(dir, "pending"), filepath.Join(dir, "live")
	for path, value := range map[string]string{source: "new", target: "old"} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := PublishStaged(source, target); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected destination conflict, got %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "old" {
		t.Fatalf("destination changed: %q, %v", got, err)
	}
}

func TestVerifyRequiresLiveProjectionDependencies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	id, _, err := j.StoreArtifact([]byte("pinned evidence"))
	if err != nil {
		t.Fatal(err)
	}
	err = j.AppendProjectionCommit(Record{
		FormatVersion: 2, RecordID: "c", SessionID: "s", TaskID: "t", AgentID: "a", Kind: KindProjectionCommit,
		ProjectionCommit: &ProjectionCommit{Revision: 1, PinnedArtifacts: []string{id}},
	}, []byte("snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(path+".artifacts", id)); err != nil {
		t.Fatal(err)
	}
	if err := Verify(path); err == nil {
		t.Fatal("accepted a snapshot with missing live evidence")
	}
}

func TestManagedMemoryPoolLimits(t *testing.T) {
	pool := NewMemoryPool(0, 0) // defaults: 64 MiB agent, 192 MiB root
	if err := pool.Acquire("a1", MaxAgentBufferBytes); err != nil {
		t.Fatalf("acquire 64MiB failed: %v", err)
	}
	if err := pool.Acquire("a1", 1); !errors.Is(err, ErrManagedMemoryLimit) {
		t.Fatalf("expected per-agent limit error, got %v", err)
	}
	if err := pool.Acquire("a2", MaxAgentBufferBytes); err != nil {
		t.Fatalf("acquire a2 64MiB failed: %v", err)
	}
	if err := pool.Acquire("a3", MaxAgentBufferBytes); err != nil {
		t.Fatalf("acquire a3 64MiB failed: %v", err)
	}
	// Root is now at 192 MiB; a4 must be rejected by root cap.
	if err := pool.Acquire("a4", 1); !errors.Is(err, ErrManagedMemoryLimit) {
		t.Fatalf("expected root limit error, got %v", err)
	}
	pool.Release("a2", MaxAgentBufferBytes)
	if err := pool.Acquire("a4", 1024); err != nil {
		t.Fatalf("expected acquire after release to succeed, got %v", err)
	}

	// Concurrency sanity under race detector.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			agent := fmt.Sprintf("worker-%d", id)
			for range 50 {
				if err := pool.Acquire(agent, 1<<20); err == nil {
					pool.Release(agent, 1<<20)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestPortableSearchAndPaginationBounds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()

	scope := RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "a1"}
	other := RecordScope{SessionID: "s1", TaskID: "t2", AgentID: "a1"}

	// Append 65 records with secrets in private fields + mixed artifacts + error paths.
	for i := 0; i < 65; i++ {
		recID := fmt.Sprintf("rec-%03d-%s", i, strings.Repeat("x", 80))
		if i%2 == 0 {
			if err := j.AppendOutcome(Record{
				FormatVersion: 2, RecordID: recID, SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
				Kind: KindToolResult,
				Outcome: &Outcome{
					ToolCallID: fmt.Sprintf("c-%d", i),
					Effect:     EffectNoChange,
					Success:    i%4 == 0,
					Message:    "SUPER_SECRET_ERROR_PATH",
				},
			}, []byte("SUPER_SECRET_TOOL_OUTPUT")); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := j.Append(Record{
				FormatVersion: 2, RecordID: recID, SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
				Kind: KindCompactionSchedule,
				CompactionSchedule: &CompactionSchedule{
					ScheduleID: fmt.Sprintf("sched-%d", i),
					Origin:     CompactionManual,
					Focus:      "SUPER_SECRET_FOCUS_TEXT",
				},
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	// List page capped at 50 items and <= 64 KiB JSON.
	page1, cursor := j.List(scope, 0, 100)
	if len(page1) != maxRecordPage || cursor != maxRecordPage {
		t.Fatalf("page1 len=%d cursor=%d, want 50/50", len(page1), cursor)
	}
	encoded, err := json.Marshal(page1)
	if err != nil || len(encoded) > maxPortablePageBytes {
		t.Fatalf("page1 bytes=%d err=%v", len(encoded), err)
	}
	if bytes.Contains(encoded, []byte("SUPER_SECRET")) {
		t.Fatalf("portable page leaked private fields: %s", encoded)
	}

	// Search filters by Kind + HasArtifact, capped at 50 hits and <= 64 KiB.
	wantArt := true
	hits, next := j.Search(scope, PortableQuery{Kind: KindToolResult, HasArtifact: &wantArt, Limit: 100})
	if len(hits) != 33 || next != 0 {
		t.Fatalf("search hits=%d next=%d, want 33/0", len(hits), next)
	}
	searchJSON, _ := json.Marshal(hits)
	if len(searchJSON) > maxPortablePageBytes || bytes.Contains(searchJSON, []byte("SUPER_SECRET")) {
		t.Fatalf("search output invalid or leaked secret")
	}

	// Unauthorized scope sees zero hits and zero disclosure.
	if unauthHits, unauthCursor := j.Search(other, PortableQuery{Limit: 10}); len(unauthHits) != 0 || unauthCursor != 0 {
		t.Fatalf("unauthorized search disclosed records: %+v", unauthHits)
	}
}

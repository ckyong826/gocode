package journal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/ckyong826/gocode/internal/testutil"
)

func TestJournalCreateAndClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	if err := j.Append(Record{}); err == nil {
		t.Fatal("invalid record was accepted")
	}
	intentRecord := Record{
		FormatVersion: 2, RecordID: "r1", SessionID: "s1",
		TaskID: "t1", AgentID: "a1", OperationID: "op1",
		Kind: KindIntent, Intent: &Intent{Tool: "write", Target: "notes.txt"},
	}
	if err := j.Append(intentRecord); err != nil {
		t.Fatal(err)
	}
	if offset, ok := j.recordOffsets["r1"]; !ok || offset != 0 || len(j.recordOffsets) != 1 {
		t.Fatalf("new journal index = %v, want only r1 at offset 0", j.recordOffsets)
	}
	if r, err := j.lookupRecord("r1"); err != nil || r.Intent == nil || r.Intent.Target != "notes.txt" {
		t.Fatalf("lookup after append = %+v, %v, want intent for notes.txt", r, err)
	}
	if _, err := j.lookupRecord("missing"); !errors.Is(err, errRecordNotFound) {
		t.Fatalf("lookup of missing ID = %v, want not found", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := testutil.HelperCommand(t, t.Context(), "TestJournalLockHelper", path).CombinedOutput(); err != nil {
		t.Fatalf("second process: %v\n%s", err, out)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := j.Append(Record{}); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Append after Close = %v, want closed error", err)
	}
	if duplicate, err := Create(path); !errors.Is(err, os.ErrExist) {
		if duplicate != nil {
			duplicate.Close()
		}
		t.Fatalf("Create at existing path = %v, want already exists error", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("Create at existing path changed the journal")
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	if offset, ok := reopened.recordOffsets["r1"]; !ok || offset != 0 {
		t.Fatalf("rebuilt journal index = %v, want r1 at offset 0", reopened.recordOffsets)
	}
	if err := reopened.Append(intentRecord); err == nil {
		t.Fatal("duplicate record ID was accepted")
	}
	afterDuplicate, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterDuplicate, before) {
		t.Fatalf("duplicate append changed the journal: %q", afterDuplicate)
	}
	if err := reopened.Append(Record{
		FormatVersion: 2, RecordID: "r2", SessionID: "s1",
		TaskID: "t1", AgentID: "a1", OperationID: "op1",
		Kind: KindStart, Start: &Start{Tool: "write", Target: "notes.txt"},
	}); err != nil {
		t.Fatal(err)
	}
	if offset, ok := reopened.recordOffsets["r2"]; !ok || offset != int64(len(before)) {
		t.Fatalf("updated journal index = %v, want r2 at offset %d", reopened.recordOffsets, len(before))
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	indexed, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer indexed.Close()
	if r, err := indexed.lookupRecord("r2"); err != nil || r.Start == nil || r.Start.Target != "notes.txt" {
		t.Fatalf("lookup after reopening = %+v, %v, want start for notes.txt", r, err)
	}
	after, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(after, before) || len(after) == len(before) {
		t.Fatal("append after reopening failed to preserve existing records")
	}
	decoder := json.NewDecoder(bytes.NewReader(after))
	for _, want := range []int64{1, 2} {
		var r Record
		if err := decoder.Decode(&r); err != nil {
			t.Fatal(err)
		}
		if r.Sequence != want {
			t.Fatalf("sequence = %d, want %d", r.Sequence, want)
		}
	}
}

func TestJournalLockHelper(t *testing.T) {
	args, ok := testutil.HelperArgs()
	if !ok {
		t.Skip("subprocess helper")
	}
	if j, err := Open(args[0]); !errors.Is(err, errJournalInUse) {
		if j != nil {
			j.Close()
		}
		t.Fatalf("Open() = %v, want journal in use", err)
	}
}

func TestJournalReopensInputAndIntent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	const prompt = "  Update notes.txt.\nKeep the café heading.\r\n "
	if err := j.Append(Record{
		FormatVersion: 2, RecordID: "input", SessionID: "s1",
		TaskID: "t1", AgentID: "a1", Kind: KindAcceptedInput,
		Input: &Input{Text: prompt},
	}); err != nil {
		t.Fatal(err)
	}
	want := Intent{Tool: "write", Target: "notes.txt"}
	if err := j.Append(Record{
		FormatVersion: 2, RecordID: "r1", SessionID: "s1",
		TaskID: "t1", AgentID: "a1", OperationID: "op1", Kind: KindIntent,
		Intent: &want,
	}); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	input, err := reopened.lookupRecord("input")
	if err != nil || input.Input == nil || input.Input.Text != prompt || input.OperationID != "" {
		t.Fatalf("lookup input = %+v, %v, want exact prompt and no operation ID", input, err)
	}
	got, err := reopened.lookupRecord("r1")
	if err != nil || got.Kind != KindIntent || got.Intent == nil || *got.Intent != want {
		t.Fatalf("lookup intent = %+v, %v, want %+v", got, err, want)
	}
	if len(reopened.recordOffsets) != 2 || len(reopened.operations) != 1 {
		t.Fatalf("want two records and one operation after reopening, got %v and %v", reopened.recordOffsets, reopened.operations)
	}
}

func TestJournalOperationTransitions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	for _, tc := range []struct {
		name    string
		op      string
		kind    RecordKind
		wantErr bool
	}{
		{"intent A", "A", KindIntent, false},
		{"start B without intent", "B", KindStart, true},
		{"outcome A before start", "A", KindOutcome, true},
		{"start A", "A", KindStart, false},
		{"duplicate start A", "A", KindStart, true},
		{"outcome A", "A", KindOutcome, false},
		{"duplicate outcome A", "A", KindOutcome, true},
	} {
		r := Record{
			FormatVersion: 2, RecordID: tc.name, SessionID: "s1",
			TaskID: "t1", AgentID: "a1", OperationID: tc.op, Kind: tc.kind,
		}
		switch tc.kind {
		case KindIntent:
			r.Intent = &Intent{Tool: "write"}
		case KindStart:
			r.Start = &Start{Tool: "write"}
		case KindOutcome:
			r.Outcome = &Outcome{Effect: EffectUnknown}
		}
		if err := j.Append(r); (err != nil) != tc.wantErr {
			t.Fatalf("%s: Append() = %v, want error: %v", tc.name, err, tc.wantErr)
		}
	}
	if j.lastSequence != 3 || len(j.recordOffsets) != 3 {
		t.Fatalf("rejected transitions changed the journal: sequence=%d index=%v", j.lastSequence, j.recordOffsets)
	}
	want := operationState{kind: KindOutcome, effect: EffectUnknown}
	if got := j.operations["A"]; got != want {
		t.Fatalf("saved operation state = %+v, want %+v", got, want)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := reopened.operations["A"]; got != want {
		t.Fatalf("reopened operation state = %+v, want %+v", got, want)
	}
	if _, err := appendRecord(reopened.file, Record{
		FormatVersion: 2, Sequence: 4, RecordID: "invalid restart", SessionID: "s1",
		TaskID: "t1", AgentID: "a1", OperationID: "A", Kind: KindStart,
		Start: &Start{Tool: "write"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(path); err == nil {
		reopened.Close()
		t.Fatal("Open accepted an invalid operation transition")
	}
}

func TestUncertainOperations(t *testing.T) {
	j := Journal{operations: map[string]operationState{
		"planned":        {kind: KindIntent},
		"started":        {kind: KindStart},
		"unknown-effect": {kind: KindOutcome, effect: EffectUnknown},
		"changed":        {kind: KindOutcome, effect: EffectChanged},
		"no-change":      {kind: KindOutcome, effect: EffectNoChange},
	}}
	want := []string{"started", "unknown-effect"}
	if got := j.UncertainOperations(); !slices.Equal(got, want) {
		t.Fatalf("uncertainOperations() = %v, want %v", got, want)
	}
}

func TestOpenCorruptJournalPreservesFileAndReleasesLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	const corrupt = "{\n"
	if err := os.WriteFile(path, []byte(corrupt), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		j, err := Open(path)
		if j != nil {
			j.Close()
		}
		var syntaxErr *json.SyntaxError
		if !errors.As(err, &syntaxErr) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("Open() = %v, want corrupt JSON error", err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != corrupt {
		t.Fatal("Open changed a corrupt complete line")
	}
}

func TestBlockedJournalRejectsAppend(t *testing.T) {
	j := Journal{blocked: true}
	if err := j.Append(Record{}); !errors.Is(err, errJournalBlocked) {
		t.Fatalf("Append() = %v, want blocked error before validating or writing", err)
	}
}

func TestJournalConcurrentAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()

	const count = 8
	var writers sync.WaitGroup
	for i := range count {
		writers.Go(func() {
			id := fmt.Sprintf("op%d", i)
			if err := j.Append(Record{
				FormatVersion: 2, RecordID: id,
				SessionID: "s1", TaskID: "t1", AgentID: "a1", OperationID: id,
				Kind: KindIntent, Intent: &Intent{Tool: "write", Target: "notes.txt"},
			}); err != nil {
				t.Errorf("Append(%s): %v", id, err)
			}
		})
	}
	writers.Wait()

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	seen := make(map[string]bool)
	for {
		var r Record
		err := decoder.Decode(&r)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if seen[r.RecordID] {
			t.Fatalf("duplicate record %q", r.RecordID)
		}
		if want := int64(len(seen) + 1); r.Sequence != want {
			t.Fatalf("sequence = %d, want %d", r.Sequence, want)
		}
		seen[r.RecordID] = true
	}
	if len(seen) != count {
		t.Fatalf("got %d distinct records, want %d", len(seen), count)
	}
}

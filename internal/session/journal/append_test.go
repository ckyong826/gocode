package journal

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type syncFailFile struct {
	*os.File
	failures int
	err      error
}

func (f *syncFailFile) Sync() error {
	if f.failures > 0 {
		f.failures--
		return f.err
	}
	return f.File.Sync()
}

func TestAppendRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	r := Record{
		FormatVersion: 2, Sequence: 1, RecordID: "r1", SessionID: "s1",
		TaskID: "t1", AgentID: "a1", OperationID: "op1", Kind: KindStart,
		Start: &Start{Tool: "write", Target: "notes.txt"},
	}
	if offset, err := appendRecord(file, r); err != nil || offset != 0 {
		t.Fatalf("appendRecord() = %d, %v, want offset 0 and no error", offset, err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved Record
	if len(before) == 0 || before[len(before)-1] != '\n' ||
		json.Unmarshal(before, &saved) != nil || saved.RecordID != r.RecordID {
		t.Fatalf("want one JSONL record, got %q", before)
	}

	r.RecordID, r.OperationID, r.Sequence = "r2", "op2", 2
	syncErr := errors.New("injected sync failure")
	fault := &syncFailFile{File: file, failures: 1, err: syncErr}
	if _, err := appendRecord(fault, r); !errors.Is(err, syncErr) || errors.Is(err, errAppendUncertain) {
		t.Fatalf("want append error with successful repair, got %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("repair did not preserve original contents: %q", after)
	}

	fault.failures = 2
	if _, err := appendRecord(fault, r); !errors.Is(err, syncErr) || !errors.Is(err, errAppendUncertain) {
		t.Fatalf("want uncertain append after repair sync failed, got %v", err)
	}
}

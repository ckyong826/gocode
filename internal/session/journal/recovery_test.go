package journal

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenCompletesPublishedRepairIntent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	intent := repairIntent{ID: "repair-1", Recovery: Recovery{TruncatedBytes: 25}}
	for range 2 {
		// The first marker represents a crash after truncation. The second
		// represents a crash after the outcome synced but before marker cleanup.
		if err := saveRepairIntent(path+".repair", intent); err != nil {
			t.Fatal(err)
		}
		j, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		r, err := j.lookupRecord(intent.ID)
		closeErr := j.Close()
		if err != nil || closeErr != nil || r.Recovery == nil || *r.Recovery != intent.Recovery || r.Sequence != 1 {
			t.Fatalf("recovered record = %+v, lookup=%v close=%v", r, err, closeErr)
		}
	}
}

func TestOpenRecordsTailRepair(t *testing.T) {
	for _, tc := range []struct {
		name    string
		hasHead bool
	}{
		{"after a valid record", true},
		{"unfinished first record", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "agent.jsonl")
			j, err := Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			if tc.hasHead {
				if err := j.Append(Record{
					FormatVersion: 2, RecordID: "r1", SessionID: "s1", TaskID: "t1",
					AgentID: "a1", OperationID: "op1", Kind: KindIntent,
					Intent: &Intent{Tool: "write", Target: "notes.txt"},
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			const tail = `{"unfinished":"partial data`
			if err := os.WriteFile(path, append(bytes.Clone(before), tail...), 0600); err != nil {
				t.Fatal(err)
			}
			repaired, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := repaired.Close(); err != nil {
				t.Fatal(err)
			}

			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.HasPrefix(after, before) || bytes.Contains(after, []byte(tail)) {
				t.Fatalf("repair changed the saved prefix or retained the tail: %q", after)
			}
			record, err := DecodeRecord(after[len(before):])
			want := Recovery{TruncatedBytes: int64(len(tail)), LastValidOffset: int64(len(before))}
			if err != nil || record.Kind != KindRecovery || record.Recovery == nil || *record.Recovery != want {
				t.Fatalf("saved recovery = %+v, %v, want %+v", record, err, want)
			}

			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			got, err := reopened.lookupRecord(record.RecordID)
			wantCount := 1
			if tc.hasHead {
				wantCount++
			}
			if err != nil || got.Sequence != int64(wantCount) || len(reopened.recordOffsets) != wantCount {
				t.Fatalf("reopened recovery = %+v, %v, want one repair record and %d total records", got, err, wantCount)
			}
		})
	}
}

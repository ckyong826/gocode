package journal

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJournalRotatesAndRebuildsIndexedOffsets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	j.segmentLimit = 600
	for i := range 6 {
		if err := j.Append(Record{
			FormatVersion: 2, RecordID: fmt.Sprintf("r%d", i), SessionID: "s", TaskID: "t",
			AgentID: "a", Kind: KindAcceptedInput, Input: &Input{Text: strings.Repeat("x", 100)},
		}); err != nil {
			j.Close()
			t.Fatal(err)
		}
	}
	if len(j.segments) < 2 {
		t.Fatal("journal did not rotate")
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		r, err := reopened.lookupRecord(fmt.Sprintf("r%d", i))
		if err != nil || r.Sequence != int64(i+1) {
			t.Fatalf("lookup record %d = %+v, %v", i, r, err)
		}
	}
	last := reopened.segments[len(reopened.segments)-1].file.Name()
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(last); err != nil {
		t.Fatal(err)
	}
	if missing, err := Open(path); err == nil {
		missing.Close()
		t.Fatal("reopened journal after a referenced segment disappeared")
	}
}

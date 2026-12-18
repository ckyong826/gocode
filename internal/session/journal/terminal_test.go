package journal

import (
	"path/filepath"
	"testing"
)

func TestJournalReopensTerminalRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()

	want := Terminal{Status: TerminalFailed, Reason: "provider timed out"}
	r := Record{
		FormatVersion: 2, RecordID: "terminal1", SessionID: "s1",
		TaskID: "t1", AgentID: "a1", Kind: KindTerminal, Terminal: &want,
	}
	for _, tc := range []struct {
		name   string
		change func(*Record)
	}{
		{"missing terminal", func(r *Record) { r.Terminal = nil }},
		{"missing status", func(r *Record) { r.Terminal = &Terminal{} }},
		{"unknown status", func(r *Record) { r.Terminal = &Terminal{Status: "pending"} }},
		{"operation ID", func(r *Record) { r.OperationID = "op1" }},
		{"extra payload", func(r *Record) { r.Input = &Input{Text: "prompt"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := r
			tc.change(&invalid)
			if err := j.Append(invalid); err == nil {
				t.Fatal("invalid terminal record was accepted")
			}
		})
	}
	if err := j.Append(r); err != nil {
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

	got, err := reopened.lookupRecord("terminal1")
	if err != nil || got.Kind != KindTerminal || got.Sequence != 1 || got.TaskID != r.TaskID ||
		got.Terminal == nil || *got.Terminal != want {
		t.Fatalf("lookup terminal = %+v, %v, want %+v", got, err, want)
	}
	if len(reopened.operations) != 0 {
		t.Fatalf("terminal record created operation state: %v", reopened.operations)
	}
}

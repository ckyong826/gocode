package journal

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestPortableLookupAndArtifactRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	r := Record{FormatVersion: 2, SessionID: "s", TaskID: "t", AgentID: "a"}
	r.RecordID, r.Kind, r.Input = "prompt", KindAcceptedInput, &Input{Text: "private prompt"}
	if err := j.Append(r); err != nil {
		t.Fatal(err)
	}
	r.Input, r.OperationID = nil, "op"
	r.RecordID, r.Kind, r.Intent = "intent", KindIntent, &Intent{Tool: "write", Target: "private path"}
	if err := j.Append(r); err != nil {
		t.Fatal(err)
	}
	r.RecordID, r.Kind, r.Intent, r.Start = "start", KindStart, nil, &Start{Tool: "write"}
	if err := j.Append(r); err != nil {
		t.Fatal(err)
	}
	reserved := j.reservationPath("op")
	if _, err := os.Stat(reserved); err != nil {
		t.Fatalf("start did not leave a durable storage reserve: %v", err)
	}
	r.RecordID, r.Kind, r.Start, r.Outcome = "outcome", KindOutcome, nil, &Outcome{
		Effect: EffectChanged, Success: true, Message: "private diagnostic",
	}
	if err := j.AppendOutcome(r, []byte("private tool output")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(reserved); !os.IsNotExist(err) {
		t.Fatalf("saved outcome did not release its reserve: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(path+".artifacts", fmt.Sprintf("%x", sha256.Sum256([]byte("orphan"))))
	if err := os.WriteFile(orphan, []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("unreferenced artifact survived cleanup: %v", err)
	}
	if _, ok := reopened.Lookup(RecordScope{"s", "wrong task", "a"}, "outcome"); ok {
		t.Fatal("lookup disclosed an out-of-scope record")
	}
	scope := RecordScope{"s", "t", "a"}
	result, ok := reopened.Lookup(scope, "outcome")
	if !ok || !result.HasArtifact || !result.Success {
		t.Fatalf("portable outcome = %+v", result)
	}
	if body, err := reopened.ReadPrivateArtifact(scope, "outcome"); err != nil || string(body) != "private tool output" {
		t.Fatalf("authorized recovery = %q, %v", body, err)
	}
	if body, err := reopened.ReadPrivateArtifact(RecordScope{"s", "wrong task", "a"}, "outcome"); err != errRecordNotFound || body != nil {
		t.Fatal("private artifact escaped its authorized scope")
	}
	first, cursor := reopened.List(scope, 0, 2)
	rest, next := reopened.List(scope, cursor, 2)
	data, err := json.Marshal(append(first, rest...))
	if err != nil || len(first) != 2 || len(rest) != 2 || next != 0 || bytes.Contains(data, []byte("private")) {
		t.Fatalf("portable page = %s, cursor=%d next=%d, error=%v", data, cursor, next, err)
	}
	raw, err := reopened.lookupRecord("outcome")
	if err != nil || raw.Outcome == nil || raw.Outcome.ArtifactID == "" {
		t.Fatalf("saved artifact reference = %+v, %v", raw.Outcome, err)
	}
	artifact := filepath.Join(path+".artifacts", raw.Outcome.ArtifactID)
	if got, err := os.ReadFile(artifact); err != nil || string(got) != "private tool output" {
		t.Fatalf("saved output = %q, %v", got, err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(artifact); err != nil {
		t.Fatal(err)
	}
	if missing, err := Open(path); err == nil {
		missing.Close()
		t.Fatal("reopened journal with missing pinned artifact")
	}
}

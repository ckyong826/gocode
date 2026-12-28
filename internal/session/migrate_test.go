package session

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

func TestMigrateV1PreservesSourceAndRetries(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
	s, err := Create(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	id := s.ID()
	const prompt = "  Keep café\n"
	if err := s.Begin(prompt); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateV1(dir, root, id); err == nil {
		t.Fatal("migration acquired a session already owned by a client")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(source+".lock", []byte(sessionLockMarker), 0600); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	original = append(original, '{')
	if err := os.WriteFile(source, original, 0600); err != nil {
		t.Fatal(err)
	}
	path, err := MigrateV1(dir, root, id)
	if err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, id+".v2map")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := MigrateV1(dir, root, id)
		if err != nil || got != path {
			t.Fatalf("retry returned %q, %v", got, err)
		}
	}
	for name, want := range map[string][]byte{source: original, path: first} {
		got, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("migration changed %s: %v", filepath.Base(name), err)
		}
	}
	var input, unknown bool
	scanner := bufio.NewScanner(bytes.NewReader(first))
	for scanner.Scan() {
		r, err := journal.DecodeRecord(scanner.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		input = input || r.Input != nil && r.Input.Text == prompt
		unknown = unknown || r.Legacy != nil && r.Legacy.UnknownEffects && r.Legacy.TornBytes == 1
		if r.Kind == journal.KindStart || r.Kind == journal.KindOutcome {
			t.Fatal("migration invented evidence of a tool execution")
		}
	}
	if err := scanner.Err(); err != nil || !input || !unknown {
		t.Fatalf("migration input=%v unknown=%v error=%v", input, unknown, err)
	}
	resumed, err := Resume(dir, root, id)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if !resumed.Interrupted() || resumed.Usage() != (provider.Usage{}) {
		t.Fatal("v1 resume did not preserve its existing recovery behavior")
	}
}

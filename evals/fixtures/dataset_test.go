package fixtures_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/evals/fixtures"
)

func TestE101_DatasetCanonicalAndIndependent(t *testing.T) {
	cases, err := fixtures.Load()
	if err != nil {
		t.Fatal(err)
	}
	// Preserve the original benchmark tasks, while allowing new cases
	// using the existing policies without modifying the loader or tests.
	seen := map[string]bool{}
	for _, f := range cases {
		seen[f.ID] = true
	}
	for _, id := range []string{"E01", "E02", "E03", "E04", "E05"} {
		if !seen[id] {
			t.Fatalf("original benchmark case %s missing", id)
		}
	}
	before, err := fixtures.NewSnapshot(cases)
	if err != nil {
		t.Fatal(err)
	}
	cases[0].Workspace["go.mod"] = "changed"
	again, err := fixtures.Load()
	if err != nil || again[0].Workspace["go.mod"] == "changed" {
		t.Fatal("dataset shared mutable state")
	}
	after, err := fixtures.NewSnapshot(again)
	if err != nil || after.Revision() != before.Revision() {
		t.Fatal("dataset loading is not deterministic")
	}
}

func TestE102_InvalidManifest(t *testing.T) {
	cases, err := fixtures.Load()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	valid := string(data)
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"empty", "[]", "expected one"},
		{"unknown", strings.Replace(valid, `"id":"E01"`, `"id":"E01","unknown":1`, 1), "unknown field"},
		{"duplicate", strings.Replace(valid, `"id":"E01"`, `"id":"E01","id":"E02"`, 1), "duplicate"},
		{"escape", strings.Replace(valid, `"price.go":`, `"../outside":`, 1), "invalid fixture path"},
		{"collision", strings.Replace(valid, `"price.go":`, `"Price.go":"x","price.go":`, 1), "collision"},
		{"exposed", strings.Replace(valid, `"sum.go":`, `"acceptance_test.go":"x","sum.go":`, 1), "acceptance exposed"},
		{"reference", strings.Replace(valid, `"allowed_changes":["sum.go"]`, `"allowed_changes":["different.go"]`, 1), "reference changes prohibited"},
		{"trailing", valid + " true", "trailing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := fixtures.Decode(strings.NewReader(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

func TestE118_SnapshotBindsContentAndSelection(t *testing.T) {
	cases, err := fixtures.Load()
	if err != nil {
		t.Fatal(err)
	}
	all, err := fixtures.NewSnapshot(cases)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := fixtures.NewSnapshot(cases[1:2])
	if err != nil || selected.Revision() == all.Revision() {
		t.Fatal("selection not identified")
	}
	cases[1].Prompt += " changed"
	changed, err := fixtures.NewSnapshot(cases[1:2])
	if err != nil || changed.Revision() == selected.Revision() {
		t.Fatal("changed prompt not identified")
	}
	first, err := selected.Cases()
	if err != nil {
		t.Fatal(err)
	}
	first[0].Workspace["sum.go"] = "mutated"
	second, err := selected.Cases()
	if err != nil || second[0].Workspace["sum.go"] == "mutated" {
		t.Fatal("snapshot exposed mutable content")
	}
}

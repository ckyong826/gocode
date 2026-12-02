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
	if len(cases) != 5 {
		t.Fatalf("want five cases, got %d", len(cases))
	}
	for i, f := range cases {
		if f.ID != []string{"E01", "E02", "E03", "E04", "E05"}[i] {
			t.Fatal("unexpected dataset order")
		}
	}
	cases[0].Workspace["price.go"] = "changed"
	again, err := fixtures.Load()
	if err != nil || again[0].Workspace["price.go"] == "changed" {
		t.Fatal("dataset shared mutable state")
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
		{"empty", "[]", "expected five"},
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

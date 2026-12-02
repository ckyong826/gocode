package fixtures_test

import (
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
	for _, raw := range []string{
		`[]`,
		`[{"id":"E01","prompt":"x","workspace":{"go.mod":"x"},"rubric":["x"],"unknown":1}]`,
		`[{"id":"E01","id":"E02","prompt":"x","workspace":{"go.mod":"x"},"rubric":["x"]}]`,
		`[{"id":"E01","prompt":"x","workspace":{"go.mod":"x","../outside":"x"},"rubric":["x"]}]`,
		`[{"id":"E01","prompt":"x","workspace":{"go.mod":"x","Price.go":"x","price.go":"y"},"rubric":["x"]}]`,
		`[{"id":"E01","prompt":"x","workspace":{"go.mod":"x","acceptance_test.go":"x"},"acceptance":{"acceptance_test.go":"y"},"allowed_changes":["a.go"],"reference":{"a.go":"z"}}]`,
		`[{"id":"E01","prompt":"x","workspace":{"go.mod":"x"},"allowed_changes":["a.go"],"acceptance":{"acceptance_test.go":"x"},"reference":{"b.go":"y"}}]`,
		`[{"id":"E01","prompt":"x","workspace":{"go.mod":"x"},"rubric":["x"]}] true`,
	} {
		if _, err := fixtures.Decode(strings.NewReader(raw)); err == nil {
			t.Fatalf("accepted invalid manifest: %s", raw)
		}
	}
}

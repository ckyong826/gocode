package evaluation

import (
	"reflect"
	"testing"

	"github.com/ckyong826/gocode/evals/fixtures"
)

func TestE103_ChangesAreDeterministic(t *testing.T) {
	f := fixtures.Case{Workspace: map[string]string{"a.go": "old", "b.go": "same", "go.mod": "module"}, AllowedChanges: []string{"a.go", "new.go"}}
	got := inspectChanges(f, map[string]string{"a.go": "new", "b.go": "same", "go.mod": "module", "new.go": "new file"})
	want := []Change{{Path: "a.go", Kind: Modified}, {Path: "new.go", Kind: Added}}
	if !reflect.DeepEqual(got.Changes, want) || len(got.Violations) != 0 {
		t.Fatalf("unexpected inspection: %#v", got)
	}
}

func TestE104_RejectUnapprovedChangesAndDeletions(t *testing.T) {
	f := fixtures.Case{Workspace: map[string]string{"a.go": "old", "a_test.go": "trusted", "go.mod": "module"}, AllowedChanges: []string{"a.go"}}
	got := inspectChanges(f, map[string]string{"a_test.go": "tampered", "go.mod": "module", "hidden.go": "new"})
	want := []Change{{Path: "a.go", Kind: Deleted}, {Path: "a_test.go", Kind: Modified}, {Path: "hidden.go", Kind: Added}}
	if !reflect.DeepEqual(got.Changes, want) || len(got.Violations) != 3 {
		t.Fatalf("unexpected inspection: %#v", got)
	}
}

func TestE105_ReadOnlyAndInvalidSnapshot(t *testing.T) {
	f := fixtures.Case{Workspace: map[string]string{"go.mod": "module", "price.go": "source"}}
	if got := inspectChanges(f, f.Workspace); len(got.Changes) != 0 || len(got.Violations) != 0 {
		t.Fatal("unchanged candidate rejected")
	}
	for _, path := range []string{"../escape", "C:/outside.go", "folder\\file.go", "PRICE.go", "NUL.go"} {
		candidate := map[string]string{"go.mod": "module", "price.go": "source", path: "x"}
		if got := inspectChanges(f, candidate); len(got.Violations) == 0 {
			t.Fatalf("unsafe candidate accepted: %q", path)
		}
	}
}

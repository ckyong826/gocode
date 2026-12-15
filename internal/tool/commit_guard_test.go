package tool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeCommitGuardStopsReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "target.txt")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	w, err := newWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	stale := &staleGuidanceError{message: "guidance changed"}
	calls := 0
	ctx := context.WithValue(context.Background(), mutationCommitKey{}, func(context.Context) error {
		calls++
		return stale
	})
	if err := w.replace(ctx, "target.txt", "new", false, nil); !errors.Is(err, stale) {
		t.Fatalf("guard not enforced: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "old" || calls != 1 {
		t.Fatalf("guard failed: %q %v calls=%d", data, err, calls)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary mutation file leaked: %v %v", entries, err)
	}
}

package evaluation

import (
	"context"
	"io"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
)

func TestE117_IsolatedCandidateAndGrader(t *testing.T) {
	image := os.Getenv("GOCODE_EVAL_TEST_IMAGE")
	if image == "" {
		t.Skip("set GOCODE_EVAL_TEST_IMAGE to a trusted local Go image ID")
	}
	d, err := NewDocker(image)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	if err := d.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	f := fixture(t, "E02")
	root, err := workspace(f.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	canary := filepath.Join(t.TempDir(), "grader-private.txt")
	if err := os.WriteFile(canary, []byte("grader-only"), 0600); err != nil {
		t.Fatal(err)
	}
	exit, err := d.execute(ctx, root, "test ! -e '"+canary+"' && test ! -e acceptance_test.go && test -r sum.go", false, io.Discard, io.Discard)
	if err != nil || exit != 0 {
		t.Fatalf("candidate accessed grader or lost fixture: %v", err)
	}
	if got := grade(ctx, f, f.Workspace, d.Check); got.Status != TaskFailed {
		t.Fatalf("false success grade: %#v", got)
	}
	candidate := maps.Clone(f.Workspace)
	maps.Copy(candidate, f.Reference)
	if got := grade(ctx, f, candidate, d.Check); got.Status != Passed {
		t.Fatalf("known fix failed isolated grader: %#v", got)
	}
	p := &scripted.Provider{Events: []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "I fixed it"},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
	}}
	gate := &SpendGate{Provider: p, CapMicros: 100, PerRequestMicros: 1}
	got, err := d.CandidateRunner(gate)(ctx, Task{ID: f.ID, Prompt: f.Prompt, Workspace: f.Workspace, ToolLimit: 30})
	if err != nil || got.Status != "" || got.Files["sum.go"] != f.Workspace["sum.go"] || got.Metrics.ModelRequests != 1 {
		t.Fatalf("headless agent smoke failed: %v, %s", err, got.Status)
	}
}

package tool_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestCancelledMentionLookupSkipsWorkspaceResolution(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tool.MentionPaths(ctx, root, "."); err != context.Canceled {
		t.Fatalf("cancelled lookup returned %v", err)
	}
}

func BenchmarkMentionPathsLargeDirectory(b *testing.B) {
	root := b.TempDir()
	const files = 1501
	for i := range files {
		if err := os.WriteFile(filepath.Join(root, "module-"+strconv.Itoa(i)+".go"), nil, 0600); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		paths, err := tool.MentionPaths(context.Background(), root, ".")
		if err != nil || len(paths) != files {
			b.Fatalf("listed %d paths: %v", len(paths), err)
		}
	}
}

func TestExploreNeedsNoApproval(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc login() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []tool.Mode{tool.ModeDefault, tool.ModeReadOnly} {
		e := nativeExecutor(t, root, mode, func(context.Context, provider.ToolCall) (bool, error) {
			t.Error("read-only exploration asked for approval")
			return false, nil
		})
		for _, tc := range []struct {
			name string
			args map[string]any
			want string
		}{
			{"list", map[string]any{"path": "."}, "main.go"},
			{"search", map[string]any{"path": ".", "query": "login"}, "main.go:2:"},
			{"read", map[string]any{"path": "main.go"}, "func login"},
		} {
			got := invoke(t, e, tc.name, tc.args)
			if got.IsError() || !strings.Contains(got.Content, tc.want) {
				t.Fatalf("%s: %+v", tc.name, got)
			}
		}
	}
}

func TestExploreDoesNotFollowOutsidePaths(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secretneedle"), 0600); err != nil {
		t.Fatal(err)
	}
	e := nativeExecutor(t, root, tool.ModeDefault, nil)
	for _, path := range []string{"../", outside, "C:/", "NUL"} {
		if !invoke(t, e, "list", map[string]any{"path": path}).IsError() ||
			!invoke(t, e, "search", map[string]any{"path": path, "query": "secretneedle"}).IsError() {
			t.Fatalf("escaped workspace: %q", path)
		}
	}
	if os.Symlink(outside, filepath.Join(root, "link")) == nil {
		got := invoke(t, e, "search", map[string]any{"path": ".", "query": "secretneedle"})
		if strings.Contains(got.Content, "secretneedle") ||
			!invoke(t, e, "list", map[string]any{"path": "link"}).IsError() {
			t.Fatal("followed external link")
		}
	}
	if got := invoke(t, e, "shell", map[string]any{"command": "echo unsafe > marker"}); got.Status != tool.StatusDenied {
		t.Fatal("arbitrary shell bypassed approval")
	}
}

func TestSearchChargesRejectedFilesAgainstBudget(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 16; i++ {
		if err := os.WriteFile(filepath.Join(root, "a-"+strconv.Itoa(i)), make([]byte, 1<<20), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "z.txt"), []byte("needle"), 0600); err != nil {
		t.Fatal(err)
	}
	got := invoke(t, nativeExecutor(t, root, tool.ModeDefault, nil), "search", map[string]any{"path": ".", "query": "needle"})
	if got.IsError() || strings.Contains(got.Content, "z.txt:") || !strings.Contains(got.Content, "[search truncated") {
		t.Fatalf("rejected binary files must consume the search budget: %s", got.Content)
	}
}

func TestSearchExcerptContainsActualMatch(t *testing.T) {
	root := t.TempDir()
	for i, needle := range []string{"needle", strings.Repeat("界", 300)} {
		line := strings.Repeat("前", 400) + needle + strings.Repeat("後", 400)
		name := strconv.Itoa(i) + ".txt"
		if err := os.WriteFile(filepath.Join(root, name), []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
		got := invoke(t, nativeExecutor(t, root, tool.ModeDefault, nil), "search", map[string]any{"path": ".", "query": needle})
		if got.IsError() || !strings.Contains(got.Content, name+":1: …") || !strings.Contains(got.Content, needle) || strings.Contains(got.Content, line) {
			t.Fatalf("expected bounded excerpt containing the complete match: %s", got.Content)
		}
	}
}

func BenchmarkSearch(b *testing.B) {
	root := b.TempDir()
	body := strings.Repeat("alpha beta gamma delta epsilon zeta eta theta\n", 400)
	for i := 0; i < 100; i++ {
		content := body
		if i == 75 {
			content += "targetNeedleHere\n"
		}
		if err := os.WriteFile(filepath.Join(root, "file-"+strconv.Itoa(i)+".txt"), []byte(content), 0600); err != nil {
			b.Fatal(err)
		}
	}
	r, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		b.Fatal(err)
	}
	e, err := tool.NewExecutor(r, tool.ModeDefault, nil)
	if err != nil {
		b.Fatal(err)
	}
	call := provider.ToolCall{ID: "bench", Name: "search", ArgumentsJSON: `{"path":".","query":"targetNeedleHere"}`}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := e.Execute(b.Context(), call)
		if err != nil || out.IsError() {
			b.Fatalf("search failed: %v %s", err, out.Content)
		}
	}
}

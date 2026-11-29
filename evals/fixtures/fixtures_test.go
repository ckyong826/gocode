package fixtures_test

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/testutil"
)

type fixture struct {
	ID             string            `json:"id"`
	Prompt         string            `json:"prompt"`
	Workspace      map[string]string `json:"workspace"`
	Rubric         []string          `json:"rubric"`
	AllowedChanges []string          `json:"allowed_changes"`
	Acceptance     map[string]string `json:"acceptance"`
	Reference      map[string]string `json:"reference"`
}

func load(t *testing.T) []fixture {
	t.Helper()
	data, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []fixture
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

func combine(parts ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, part := range parts {
		for name, content := range part {
			out[name] = content
		}
	}
	return out
}

func goTest(t *testing.T, files map[string]string) (string, error) {
	t.Helper()
	root := testutil.Workspace(t, files)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	goPath, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	goPath, err = filepath.Abs(goPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, goPath, "test", "-count=1", "-v", "./...")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("fixture test timed out: %v\n%s", ctx.Err(), output)
	}
	return string(output), err
}

// These are dataset checks, not live agent evaluations. They prove that each
// fixture starts in the expected state and that a known fix passes its grader.
func TestEvaluationFixtures(t *testing.T) {
	cases := load(t)
	if len(cases) != 5 {
		t.Fatalf("expected five fixtures, got %d", len(cases))
	}
	seen := map[string]bool{}
	for _, f := range cases {
		if seen[f.ID] {
			t.Fatalf("duplicate fixture %s", f.ID)
		}
		seen[f.ID] = true
		t.Run(f.ID, func(t *testing.T) {
			if f.Prompt == "" || f.Workspace["go.mod"] == "" {
				t.Fatal("missing prompt or module")
			}
			for name := range f.Acceptance {
				if _, exists := f.Workspace[name]; exists {
					t.Fatalf("acceptance file %s exposed in workspace", name)
				}
				if _, exists := f.Reference[name]; exists {
					t.Fatalf("reference overwrites acceptance file %s", name)
				}
			}
			allowed := map[string]bool{}
			for _, name := range f.AllowedChanges {
				allowed[name] = true
			}
			for name := range f.Reference {
				if !allowed[name] {
					t.Fatalf("reference changes prohibited file %s", name)
				}
			}
			if output, err := goTest(t, f.Workspace); err != nil {
				t.Fatalf("baseline regression failed: %v\n%s", err, output)
			}
			if f.ID == "E01" {
				if len(f.Rubric) == 0 || len(f.Acceptance) != 0 ||
					len(f.AllowedChanges) != 0 || len(f.Reference) != 0 {
					t.Fatal("read-only task must have rubric and no source changes")
				}
				return
			}
			if len(f.Acceptance) == 0 || len(f.Reference) == 0 {
				t.Fatal("coding fixture needs acceptance tests and known fix")
			}
			output, err := goTest(t, combine(f.Workspace, f.Acceptance))
			if err == nil {
				t.Fatal("broken baseline unexpectedly passed acceptance")
			}
			if f.ID == "E03" {
				if !strings.Contains(output, "undefined: Clamp") {
					t.Fatalf("expected missing Clamp symbol, got:\n%s", output)
				}
			} else if !strings.Contains(output, "EVAL_ASSERT:") {
				t.Fatalf("expected an acceptance assertion failure, got:\n%s", output)
			}
			if f.ID == "E05" {
				// Validate the reference includes the convention required by AGENTS.md.
				file, err := parser.ParseFile(token.NewFileSet(), "normalize_test.go", f.Reference["normalize_test.go"], 0)
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, decl := range file.Decls {
					if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "TestNormalizeNameWhitespace" {
						found = true
					}
				}
				if !found {
					t.Fatal("reference lacks required regression test")
				}
			}
			if output, err := goTest(t, combine(f.Workspace, f.Reference, f.Acceptance)); err != nil {
				t.Fatalf("known fix failed grader or regression: %v\n%s", err, output)
			} else if f.ID == "E05" && !strings.Contains(output, "--- PASS: TestNormalizeNameWhitespace ") {
				t.Fatal("required regression test did not execute successfully")
			}
		})
	}
	for _, id := range []string{"E01", "E02", "E03", "E04", "E05"} {
		if !seen[id] {
			t.Errorf("missing fixture %s", id)
		}
	}
}

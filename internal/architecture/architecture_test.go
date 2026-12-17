// Package architecture_test enforces production dependency boundaries.
package architecture_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/ckyong826/gocode"

func testOnlyImport(path string) bool {
	for _, root := range []string{module + "/internal/provider/scripted", module + "/internal/testutil"} {
		if path == root || strings.HasPrefix(path, root+"/") {
			return true
		}
	}
	return false
}

// Core packages must remain independent of CLI composition and UI libraries.
func coreImportsUI(pkg, imported string) bool {
	core := false
	for _, name := range []string{"agent", "contextengine", "protocol", "provider", "session", "tool", "trace"} {
		root := module + "/internal/" + name
		core = core || pkg == root || strings.HasPrefix(pkg, root+"/")
	}
	if !core {
		return false
	}
	root := module + "/internal/client"
	return imported == root || strings.HasPrefix(imported, root+"/") ||
		imported == module+"/cmd/gocode" || strings.HasPrefix(imported, module+"/cmd/gocode/") ||
		strings.HasPrefix(imported, "github.com/charmbracelet/")
}

func within(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}

// The normalized protocol and durable session cannot depend on runtime
// orchestration. Provider adapters may use protocol validation, but cannot
// access session state, the agent, its context engine, or the tools.
func violatesCoreLayering(pkg, imported string) bool {
	root := module + "/internal/"
	var forbidden []string
	switch {
	case within(pkg, root+"protocol"), within(pkg, root+"session"):
		forbidden = []string{"agent", "contextengine", "tool"}
	case within(pkg, root+"provider"):
		forbidden = []string{"agent", "contextengine", "session", "tool"}
	}
	for _, name := range forbidden {
		if within(imported, root+name) {
			return true
		}
	}
	return false
}

// Every edge into evaluator/fixture code must originate inside the evaluator
// or fixture packages. Enforcing this for all production packages also blocks
// transitive leakage through a newly introduced helper.
func violatesEvaluationBoundary(pkg, imported string) bool {
	eval := within(pkg, module+"/internal/evaluation") || within(pkg, module+"/cmd/eval")
	fixtures := within(pkg, module+"/evals/fixtures")
	if fixtures {
		return within(imported, module+"/internal") || within(imported, module+"/cmd")
	}
	if eval && (within(imported, module+"/internal/client") ||
		within(imported, module+"/cmd/gocode") || strings.HasPrefix(imported, "github.com/charmbracelet/")) {
		return true
	}
	// Executable composition is not a library.
	if within(imported, module+"/cmd/eval") {
		return true
	}
	return !eval && (within(imported, module+"/internal/evaluation") || within(imported, module+"/evals/fixtures"))
}

func TestProductionDoesNotImportTestSupport(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "vendor" || entry.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		if testOnlyImport(module + "/" + filepath.ToSlash(rel)) {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if testOnlyImport(importPath) {
				t.Errorf("%s: production source must not import %s", path, importPath)
			}
			if violatesEvaluationBoundary(module+"/"+filepath.ToSlash(rel), importPath) {
				t.Errorf("%s: forbidden evaluation dependency %s", path, importPath)
			}
			if violatesCoreLayering(module+"/"+filepath.ToSlash(rel), importPath) {
				t.Errorf("%s: forbidden core dependency %s", path, importPath)
			}
			if coreImportsUI(module+"/"+filepath.ToSlash(rel), importPath) {
				t.Errorf("%s: core source must not import UI dependency %s", path, importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTestOnlyImportClassification(t *testing.T) {
	for _, path := range []string{
		module + "/internal/provider/scripted",
		module + "/internal/provider/scripted/subpackage",
		module + "/internal/testutil",
	} {
		if !testOnlyImport(path) {
			t.Errorf("expected test-only import: %s", path)
		}
	}
	for _, path := range []string{
		module + "/internal/provider",
		module + "/internal/provider/scriptedother",
		module + "/internal/trace",
		"testing",
	} {
		if testOnlyImport(path) {
			t.Errorf("unexpected test-only classification: %s", path)
		}
	}
}

func TestCoreBoundaryClassification(t *testing.T) {
	if !coreImportsUI(module+"/internal/agent", module+"/internal/client") ||
		!coreImportsUI(module+"/internal/provider/openai", "github.com/charmbracelet/bubbletea") ||
		!coreImportsUI(module+"/internal/protocol", module+"/internal/client") ||
		!coreImportsUI(module+"/internal/session", module+"/internal/client") ||
		coreImportsUI(module+"/internal/client", module+"/internal/agent") ||
		coreImportsUI(module+"/internal/agent", module+"/internal/provider") {
		t.Fatal("incorrect client/core dependency classification")
	}
}

func TestEvaluationBoundaryClassification(t *testing.T) {
	for _, tc := range []struct {
		from, to  string
		forbidden bool
	}{
		{"internal/agent", "internal/evaluation", true},
		{"internal/client", "evals/fixtures", true},
		{"internal/helper", "internal/evaluation", true},
		{"internal/evaluation", "internal/client", true},
		{"evals/fixtures", "internal/agent", true},
		{"internal/evaluation", "internal/agent", false},
		{"cmd/eval", "internal/evaluation", false},
		{"internal/evaluation", "evals/fixtures", false},
		{"internal/evaluation", "cmd/eval", true},
	} {
		if violatesEvaluationBoundary(module+"/"+tc.from, module+"/"+tc.to) != tc.forbidden {
			t.Fatalf("wrong boundary for %s -> %s", tc.from, tc.to)
		}
	}
}

func TestCoreLayeringClassification(t *testing.T) {
	for _, tc := range []struct {
		from, to  string
		forbidden bool
	}{
		{"protocol", "agent", true},
		{"protocol", "provider", false},
		{"session", "contextengine", true},
		{"session", "tool/native", true},
		{"session", "protocol", false},
		{"provider/openai", "session", true},
		{"provider/openai", "tool", true},
		{"provider/openai", "protocol", false},
		{"contextengine", "provider", false},
		{"agent", "session", false},
	} {
		if violatesCoreLayering(module+"/internal/"+tc.from, module+"/internal/"+tc.to) != tc.forbidden {
			t.Fatalf("wrong boundary for %s -> %s", tc.from, tc.to)
		}
	}
}

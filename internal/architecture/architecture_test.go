// Package architecture_test enforces the Phase 1A test-only dependency boundary.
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

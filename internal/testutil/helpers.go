// Package testutil contains small, offline helpers for GoCode tests.
package testutil

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Workspace creates a temporary directory populated with trusted test files.
// Names use slash-separated relative paths. The test framework owns cleanup.
// This is a fixture helper, not the agent's workspace permission boundary.
func Workspace(t testing.TB, files map[string]string) string {
	t.Helper()
	root := t.TempDir()

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:") {
			t.Fatalf("invalid fixture path: %q", name)
		}
		local, err := filepath.Localize(name)
		if err != nil {
			t.Fatalf("invalid local fixture path %q: %v", name, err)
		}
		path := filepath.Join(root, local)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatalf("create fixture directory for %q: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(files[name]), 0600); err != nil {
			t.Fatalf("write fixture %q: %v", name, err)
		}
	}
	return root
}

const helperMarker = "gocode-test-helper"

// HelperCommand invokes a named test in the current test binary as a child
// process. It avoids dependencies on Bash, PowerShell or external executables.
// The caller configures output capture and working directory, then runs it.
func HelperCommand(t testing.TB, ctx context.Context, testName string, args ...string) *exec.Cmd {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("locate test executable: %v", err)
	}
	commandArgs := []string{"-test.run=^" + regexp.QuoteMeta(testName) + "$", "--", helperMarker}
	commandArgs = append(commandArgs, args...)
	return exec.CommandContext(ctx, executable, commandArgs...)
}

// HelperArgs identifies a child process started by HelperCommand and returns
// its arguments. A helper test should skip itself during ordinary test runs.
func HelperArgs() ([]string, bool) {
	for i := 1; i+1 < len(os.Args); i++ {
		if os.Args[i] == "--" && os.Args[i+1] == helperMarker {
			return os.Args[i+2:], true
		}
	}
	return nil, false
}

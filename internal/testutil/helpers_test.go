package testutil_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ckyong826/gocode/internal/testutil"
)

func TestF001_WorkspaceContents(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{
		"main.go":          "package main\n",
		"nested/empty.txt": "",
	})
	for name, want := range map[string]string{
		"main.go":          "package main\n",
		"nested/empty.txt": "",
	} {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil || string(got) != want {
			t.Fatalf("%s: got %q, err=%v; want %q", name, got, err, want)
		}
	}
}

func TestF002_WorkspacesAreIndependentAndCleaned(t *testing.T) {
	var first, second string
	t.Run("fixtures", func(t *testing.T) {
		first = testutil.Workspace(t, map[string]string{"file.txt": "first"})
		second = testutil.Workspace(t, map[string]string{"file.txt": "second"})
		if first == second {
			t.Fatal("workspaces must be distinct")
		}
		if err := os.WriteFile(filepath.Join(first, "file.txt"), []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(second, "file.txt"))
		if err != nil || string(got) != "second" {
			t.Fatalf("second workspace changed: %q, %v", got, err)
		}
	})
	for _, root := range []string{first, second} {
		if _, err := os.Stat(root); !os.IsNotExist(err) {
			t.Fatalf("workspace not cleaned: %s: %v", root, err)
		}
	}
}

func TestF003_SubprocessOutputAndExitCode(t *testing.T) {
	cmd := testutil.HelperCommand(t, context.Background(), "TestHelperProcess", "hello world")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("expected exit code 7, got %v", err)
	}
	if stdout.String() != "hello world" || stderr.String() != "test stderr" {
		t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestF004_SubprocessWorkingDirectory(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"marker.txt": "fixture"})
	cmd := testutil.HelperCommand(t, context.Background(), "TestHelperProcess", "read-marker")
	cmd.Dir = root
	got, err := cmd.Output()
	if err != nil || string(got) != "fixture" {
		t.Fatalf("output=%q err=%v", got, err)
	}
}

func TestF005_PreCanceledSubprocess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := testutil.HelperCommand(t, ctx, "TestHelperProcess", "hello")
	if err := cmd.Run(); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

// This test doubles as a portable child executable; ordinary test runs skip it.
func TestHelperProcess(t *testing.T) {
	args, ok := testutil.HelperArgs()
	if !ok {
		t.Skip("not a helper subprocess")
	}
	if len(args) != 1 {
		os.Exit(2)
	}
	if args[0] == "read-marker" {
		data, err := os.ReadFile("marker.txt")
		if err != nil {
			os.Exit(3)
		}
		fmt.Print(string(data))
		os.Exit(0)
	}
	fmt.Print(args[0])
	fmt.Fprint(os.Stderr, "test stderr")
	os.Exit(7)
}

package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/testutil"
	"github.com/ckyong826/gocode/internal/tool"
)

func nativeExecutor(t *testing.T, root string, mode tool.Mode, approve tool.Approver) *tool.Executor {
	t.Helper()
	r, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(r, mode, approve)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func invoke(t *testing.T, e *tool.Executor, name string, args map[string]any) tool.Outcome {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.Execute(context.Background(), provider.ToolCall{ID: "native-1", Name: name, ArgumentsJSON: string(raw)})
	if err != nil || result.CallID != "native-1" {
		t.Fatalf("result=%#v error=%v", result, err)
	}
	return result
}

func TestN001_ReadRange(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"main.go": "first\nsecond\nthird\n"})
	e := nativeExecutor(t, root, tool.ModeReadOnly, nil)
	r := invoke(t, e, "read", map[string]any{"path": "main.go", "start_line": 2, "end_line": 2})
	if r.IsError() || r.Content != "second\n" {
		t.Fatalf("result=%#v", r)
	}
	for _, args := range []map[string]any{
		{"path": "main.go", "start_line": 0},
		{"path": "main.go", "start_line": 3, "end_line": 2},
		{"path": "main.go", "end_line": 10000},
		{"path": "main.go", "start_line": nil},
		{"path": "main.go", "unknown": true},
	} {
		if !invoke(t, e, "read", args).IsError() {
			t.Fatal("invalid read must fail")
		}
	}
}

func TestN002_WriteEditAndDenial(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"main.go": "old\n"})
	e := nativeExecutor(t, root, tool.ModeDefault, nil)
	if !invoke(t, e, "write", map[string]any{"path": "main.go", "content": "denied"}).IsError() {
		t.Fatal("unapproved write must fail")
	}
	if got, _ := os.ReadFile(filepath.Join(root, "main.go")); string(got) != "old\n" {
		t.Fatal("denial mutated file")
	}
	e = nativeExecutor(t, root, tool.ModeFullAccess, nil)
	for _, path := range []string{"new.go", "main.go"} {
		if r := invoke(t, e, "write", map[string]any{"path": path, "content": "hello\n"}); r.IsError() {
			t.Fatalf("write failed: %#v", r)
		}
	}
	if r := invoke(t, e, "edit", map[string]any{"path": "main.go", "old_text": "hello", "new_text": "world"}); r.IsError() {
		t.Fatalf("edit failed: %#v", r)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "main.go")); string(got) != "world\n" {
		t.Fatalf("file=%q", got)
	}
	if r := invoke(t, e, "write", map[string]any{"path": "new.go", "content": ""}); r.IsError() {
		t.Fatal("empty file is valid")
	}
}

func TestJournalledWriteRejectsConcurrentTargetChange(t *testing.T) {
	for _, stage := range []string{"intent", "start"} {
		t.Run(stage, func(t *testing.T) {
			root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
			e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
			started := false
			replace := func(at string) error {
				if at == stage {
					return os.WriteFile(filepath.Join(root, "a.txt"), []byte("concurrent"), 0600)
				}
				return nil
			}
			out, err := e.ExecuteScopedWithMutationJournal(t.Context(), provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}, nil, e.NewScope(), &tool.MutationJournalHooks{
				Intent: func(string) error { return replace("intent") },
				Start:  func(string) error { started = true; return replace("start") },
			})
			if err != nil || out.Failure != tool.FailureGuidance || started != (stage == "start") {
				t.Fatalf("outcome=%+v started=%v err=%v", out, started, err)
			}
			if got, err := os.ReadFile(filepath.Join(root, "a.txt")); err != nil || string(got) != "concurrent" {
				t.Fatalf("concurrent edit overwritten: %q, %v", got, err)
			}
		})
	}
}

func TestNativeWriteStopsWhenJournalStartFails(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
	e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
	wantErr := errors.New("injected journal sync failure")
	var written []string
	_, err := e.ExecuteScopedWithMutationJournal(t.Context(), provider.ToolCall{
		ID: "w", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`,
	}, nil, e.NewScope(), &tool.MutationJournalHooks{
		Intent: func(target string) error {
			written = append(written, "intent:"+target)
			return nil
		},
		Start: func(target string) error {
			written = append(written, "start:"+target)
			return wantErr
		},
	})
	if !errors.Is(err, wantErr) || strings.Join(written, ",") != "intent:a.txt,start:a.txt" {
		t.Fatalf("execution error=%v, journal calls=%v", err, written)
	}
	if got, err := os.ReadFile(filepath.Join(root, "a.txt")); err != nil || string(got) != "old" {
		t.Fatalf("failed start allowed mutation: file=%q, error=%v", got, err)
	}
}

func TestShellRunsAfterAuthorizedStartHook(t *testing.T) {
	var intent, started bool
	registry, err := tool.NewNativeRegistry(t.TempDir(), tool.ShellConfig{
		Run: func(_ context.Context, _ string, stdout, _ io.Writer) (int, error) {
			if !intent || !started {
				t.Fatal("shell started before its journal hooks")
			}
			_, err := io.WriteString(stdout, "ok")
			return 0, err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(registry, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.ExecuteScopedWithMutationJournal(t.Context(), provider.ToolCall{
		ID: "shell", Name: "shell", ArgumentsJSON: `{"command":"echo ok"}`,
	}, nil, e.NewScope(), &tool.MutationJournalHooks{
		Intent: func(string) error { intent = true; return nil },
		Start:  func(string) error { started = true; return nil },
	})
	if err != nil || out.Status != tool.StatusSucceeded {
		t.Fatalf("shell outcome = %+v, %v", out, err)
	}
}

func TestN003_ExactEditNoMutation(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "aaa"})
	e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
	for _, old := range []string{"missing", "aa", ""} {
		if !invoke(t, e, "edit", map[string]any{"path": "a.txt", "old_text": old, "new_text": "x"}).IsError() {
			t.Fatal("missing or overlapping match must fail")
		}
		if got, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(got) != "aaa" {
			t.Fatal("failed edit mutated file")
		}
	}
}

func TestN004_WorkspaceEscape(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "inside"})
	outside := testutil.Workspace(t, map[string]string{"secret": "outside"})
	e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
	for _, path := range []string{"../secret", filepath.Join(outside, "secret"), "C:/secret", "a.txt:stream", "a.txt/../secret", "CON", "a.txt."} {
		if !invoke(t, e, "read", map[string]any{"path": path}).IsError() ||
			!invoke(t, e, "write", map[string]any{"path": path, "content": "bad"}).IsError() {
			t.Fatalf("escape allowed: %s", path)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "link")); err != nil {
		t.Logf("file symlink unavailable: %v", err)
	} else {
		if !invoke(t, e, "read", map[string]any{"path": "link"}).IsError() ||
			!invoke(t, e, "write", map[string]any{"path": "link", "content": "bad"}).IsError() {
			t.Fatal("symlink escape allowed")
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "dirlink")); err == nil {
		if !invoke(t, e, "write", map[string]any{"path": "dirlink/new", "content": "bad"}).IsError() {
			t.Fatal("directory symlink escape allowed")
		}
	}
	if got, _ := os.ReadFile(filepath.Join(outside, "secret")); string(got) != "outside" {
		t.Fatal("outside file mutated")
	}
}

func TestN005_BoundedRead(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": strings.Repeat("a", 70<<10)})
	e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
	if r := invoke(t, e, "read", map[string]any{"path": "a.txt"}); !r.IsError() {
		t.Fatal("oversize result must fail explicitly")
	}
}

func TestN006_ShellNative(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{})
	e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
	r := invoke(t, e, "shell", map[string]any{"command": "echo hello; exit 7"})
	var output struct {
		Stdout   string `json:"stdout"`
		ExitCode int    `json:"exit_code"`
	}
	if !r.IsError() || json.Unmarshal([]byte(r.Content), &output) != nil || output.ExitCode != 7 || !strings.Contains(output.Stdout, "hello") {
		t.Fatalf("result=%#v", r)
	}
}

func TestN007_ShellHelperAndTimeout(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := tool.ShellConfig{
		Executable: exe,
		PrefixArgs: []string{"-test.run=^TestNativeShellHelper$", "--", "gocode-test-helper"},
		Timeout:    3 * time.Second,
	}
	r, err := tool.NewNativeRegistry(root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(r, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	res := invoke(t, e, "shell", map[string]any{"command": "output"})
	var output struct {
		Stdout    string `json:"stdout"`
		Stderr    string `json:"stderr"`
		Truncated bool   `json:"truncated"`
	}
	if res.IsError() || json.Unmarshal([]byte(res.Content), &output) != nil || len(output.Stdout) != 32<<10 || !strings.Contains(output.Stderr, "err") || !output.Truncated {
		t.Fatalf("unexpected bounded result: error=%v stdout=%d stderr=%q truncated=%v", res.IsError(), len(output.Stdout), output.Stderr, output.Truncated)
	}
	res = invoke(t, e, "shell", map[string]any{"command": "sleep"})
	var timeout struct {
		TimedOut bool `json:"timed_out"`
	}
	if !res.IsError() || res.Failure != tool.FailureTimeout || json.Unmarshal([]byte(res.Content), &timeout) != nil || !timeout.TimedOut {
		t.Fatal("timeout must be a tool error")
	}
}

func TestNativeShellHelper(t *testing.T) {
	args, ok := testutil.HelperArgs()
	if !ok {
		t.Skip("not a helper subprocess")
	}
	switch args[0] {
	case "output":
		_, _ = os.Stdout.WriteString(strings.Repeat("x", 40<<10))
		_, _ = os.Stderr.WriteString("err")
		os.Exit(0)
	case "cancel":
		if err := os.WriteFile("started", []byte("ready"), 0600); err != nil {
			os.Exit(2)
		}
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "sleep":
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	os.Exit(1)
}

func TestN008_WindowsJunction(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows junction test")
	}
	root := testutil.Workspace(t, nil)
	outside := testutil.Workspace(t, map[string]string{"secret": "outside"})
	link := filepath.Join(root, "junction")
	if output, err := exec.Command("cmd.exe", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
		t.Fatalf("create test junction: %v: %s", err, output)
	}
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil {
			t.Error(err)
		}
	})
	e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
	if !invoke(t, e, "read", map[string]any{"path": "junction/secret"}).IsError() ||
		!invoke(t, e, "write", map[string]any{"path": "junction/new", "content": "bad"}).IsError() {
		t.Fatal("junction escape allowed")
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); !os.IsNotExist(err) {
		t.Fatal("junction write escaped workspace")
	}
}

func TestN009_CancelRunningProcess(t *testing.T) {
	root := testutil.Workspace(t, nil)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r, err := tool.NewNativeRegistry(root, tool.ShellConfig{
		Executable: exe,
		PrefixArgs: []string{"-test.run=^TestNativeShellHelper$", "--", "gocode-test-helper"},
		Timeout:    20 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(r, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := e.Execute(ctx, provider.ToolCall{ID: "cancel", Name: "shell", ArgumentsJSON: `{"command":"cancel"}`})
		done <- err
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(filepath.Join(root, "started")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("process ended before cancellation: %v", err)
		case <-ctx.Done():
			t.Fatal("process never started")
		case <-ticker.C:
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error=%v; want cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("running process did not stop promptly")
	}
}

func TestN010_ShellLaunchFailure(t *testing.T) {
	root := testutil.Workspace(t, nil)
	r, err := tool.NewNativeRegistry(root, tool.ShellConfig{Executable: filepath.Join(root, "nonexistent-shell")})
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(r, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	result := invoke(t, e, "shell", map[string]any{"command": "ignored"})
	if result.Status != tool.StatusFailed || result.Failure != tool.FailureLaunch || result.ExitCode != nil {
		t.Fatalf("launch failure = %+v", result)
	}
}

func TestN011_NativeExitStatus(t *testing.T) {
	root := testutil.Workspace(t, nil)
	e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
	command := "bash -c 'exit 7'"
	want := 7
	if runtime.GOOS == "windows" {
		command = "cmd.exe /c exit 7"
		want = 1 // PowerShell -Command reports its own exit status.
	}
	result := invoke(t, e, "shell", map[string]any{"command": command})
	if result.Status != tool.StatusFailed || result.Failure != tool.FailureExit || result.ExitCode == nil || *result.ExitCode != want {
		t.Fatalf("shell exit status = %+v, want %d", result, want)
	}
}

func TestN012_DeniedShellNeverLaunches(t *testing.T) {
	root := testutil.Workspace(t, nil)
	for _, mode := range []tool.Mode{tool.ModeDefault, tool.ModeReadOnly} {
		e := nativeExecutor(t, root, mode, nil)
		result := invoke(t, e, "shell", map[string]any{"command": "echo launched > marker.txt"})
		if result.Status != tool.StatusDenied {
			t.Fatalf("shell not denied: %#v", result)
		}
		if _, err := os.Stat(filepath.Join(root, "marker.txt")); !os.IsNotExist(err) {
			t.Fatal("denied shell launched")
		}
	}
}

func TestN014_ShellOutputBeforeCompletion(t *testing.T) {
	root := t.TempDir()
	e := nativeExecutor(t, root, tool.ModeFullAccess, nil)
	command := "printf early; while [ ! -f release ]; do sleep 0.05; done; printf late"
	if runtime.GOOS == "windows" {
		command = "Write-Output early; while (!(Test-Path release)) { Start-Sleep -Milliseconds 50 }; Write-Output late"
	}
	raw, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	output := make(chan tool.OutputDelta, 16)
	done := make(chan error, 1)
	go func() {
		result, err := e.ExecuteWithOutput(ctx, provider.ToolCall{ID: "stream", Name: "shell", ArgumentsJSON: string(raw)}, func(ctx context.Context, delta tool.OutputDelta) {
			select {
			case output <- delta:
			case <-ctx.Done():
			}
		})
		if err == nil && result.IsError() {
			err = errors.New(result.Content)
		}
		done <- err
	}()
	select {
	case delta := <-output:
		if delta.CallID != "stream" || delta.Stream != "stdout" || !strings.Contains(delta.Text, "early") {
			t.Fatalf("unexpected output: %+v", delta)
		}
	case err := <-done:
		t.Fatalf("shell ended before streaming: %v", err)
	case <-ctx.Done():
		t.Fatal("no incremental output")
	}
	if err := os.WriteFile(filepath.Join(root, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("shell did not complete")
	}
	denied := nativeExecutor(t, root, tool.ModeReadOnly, nil)
	outcome, err := denied.ExecuteWithOutput(ctx, provider.ToolCall{ID: "deny", Name: "shell", ArgumentsJSON: string(raw)}, func(context.Context, tool.OutputDelta) {
		t.Error("denied shell emitted output")
	})
	if err != nil || outcome.Status != tool.StatusDenied {
		t.Fatalf("denied outcome: %+v %v", outcome, err)
	}
}

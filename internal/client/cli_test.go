package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/session/journal"
	"github.com/ckyong826/gocode/internal/tool"
)

type cliBudgetProvider struct {
	provider.Provider
}

func (cliBudgetProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Generation: 64}
}

func TestOneShotBudgetStopsBeforeProvider(t *testing.T) {
	cfg := config{
		home: t.TempDir(), cwd: t.TempDir(), mode: tool.ModeReadOnly,
		prompt: "Hello", runTokenBudget: 1,
	}
	p := scripted.NewSequence()
	err := runClient(t.Context(), cfg, cliBudgetProvider{p}, io.Discard, io.Discard)
	if !errors.Is(err, journal.ErrBudgetLimitExceeded) {
		t.Fatalf("runClient() = %v, want budget limit error", err)
	}
	if err := p.Verify(); err != nil {
		t.Fatalf("provider called after reservation was denied: %v", err)
	}
}

func TestOneShotBudgetPersistsReservationAndKnownUsage(t *testing.T) {
	for _, known := range []bool{true, false} {
		name := "unknown usage"
		usage := provider.Usage{}
		if known {
			name = "known usage"
			usage = provider.Usage{Known: true, InputTokens: 14, OutputTokens: 3}
		}
		t.Run(name, func(t *testing.T) {
			cfg := config{
				home: t.TempDir(), cwd: t.TempDir(), mode: tool.ModeReadOnly,
				prompt: "Hello", runTokenBudget: 10000,
			}
			p := cliBudgetProvider{&scripted.Provider{Events: []provider.StreamEvent{
				{Type: provider.EventTextDelta, Text: "Hello back"},
				{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop, Usage: usage},
			}}}
			if err := runClient(t.Context(), cfg, p, io.Discard, io.Discard); err != nil {
				t.Fatal(err)
			}
			paths, err := filepath.Glob(filepath.Join(cfg.home, "sessions", "*.budget.journal.jsonl"))
			if err != nil || len(paths) != 1 {
				t.Fatalf("budget journals = %v, %v, want one", paths, err)
			}
			data, err := os.ReadFile(paths[0])
			if err != nil {
				t.Fatal(err)
			}
			lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
			wantLines := 2
			if known {
				wantLines = 3
			}
			if len(lines) != wantLines {
				t.Fatalf("got %d budget records, want %d", len(lines), wantLines)
			}
			reserved, err := journal.DecodeRecord(lines[1])
			if err != nil || reserved.Budget == nil || reserved.Budget.UsedTokens != nil ||
				reserved.Budget.ReservedTokens <= 64 {
				t.Fatalf("reservation = %+v, %v, want input and generation reserved", reserved.Budget, err)
			}
			if known {
				reported, err := journal.DecodeRecord(lines[2])
				if err != nil || reported.Budget == nil || reported.Budget.ChargeID != reserved.Budget.ChargeID ||
					reported.Budget.UsedTokens == nil || *reported.Budget.UsedTokens != 17 {
					t.Fatalf("usage = %+v, %v, want 17 for the same charge", reported.Budget, err)
				}
			}
		})
	}
}

func TestOneShotStopsBeforeProviderWhenPromptJournalRejectsInput(t *testing.T) {
	cfg := config{
		home: t.TempDir(), cwd: t.TempDir(), mode: tool.ModeReadOnly,
		prompt: "invalid UTF-8: \xff",
	}
	p := scripted.NewSequence()
	var out, diagnostics bytes.Buffer
	err := runClient(t.Context(), cfg, p, &out, &diagnostics)
	if err == nil || !strings.Contains(err.Error(), "save accepted input") || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("runClient() = %v, want prompt journal error", err)
	}
	if err := p.Verify(); err != nil {
		t.Fatalf("provider called after journal failure: %v", err)
	}
}

func TestOneShotSavesFailedAndCancelledTerminalRecords(t *testing.T) {
	providerErr := errors.New("scripted provider failure")
	for _, tc := range []struct {
		name   string
		cancel bool
		err    error
		status journal.TerminalStatus
	}{
		{"provider failure", false, providerErr, journal.TerminalFailed},
		{"cancelled", true, context.Canceled, journal.TerminalCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config{home: t.TempDir(), cwd: t.TempDir(), mode: tool.ModeReadOnly, prompt: "Hello"}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			p := &scripted.Provider{OpenErr: providerErr}
			if err := runClient(ctx, cfg, p, io.Discard, io.Discard); !errors.Is(err, tc.err) {
				t.Fatalf("runClient() = %v, want %v", err, tc.err)
			}
			paths, err := filepath.Glob(filepath.Join(cfg.home, "sessions", "*.main.journal.jsonl"))
			if err != nil || len(paths) != 1 {
				t.Fatalf("agent journals = %v, %v, want one", paths, err)
			}
			data, err := os.ReadFile(paths[0])
			if err != nil {
				t.Fatal(err)
			}
			inputLine, terminalLine, _ := bytes.Cut(data, []byte{'\n'})
			input, err := journal.DecodeRecord(inputLine)
			if err != nil || input.Kind != journal.KindAcceptedInput {
				t.Fatalf("first record = %+v, %v, want accepted input", input, err)
			}
			terminal, err := journal.DecodeRecord(terminalLine)
			if err != nil || terminal.Kind != journal.KindTerminal || terminal.TaskID != input.TaskID ||
				terminal.Terminal == nil || terminal.Terminal.Status != tc.status {
				t.Fatalf("terminal record = %+v, %v, want %s", terminal, err, tc.status)
			}
		})
	}
}

func TestC001_Config(t *testing.T) {
	env := map[string]string{
		"GOCODE_PROVIDER":  "deepseek",
		"GOCODE_MODEL":     "environment-model",
		"DEEPSEEK_API_KEY": "private-key",
	}
	root := t.TempDir()
	cfg, err := parseConfig([]string{"--cwd", root, "--model", "flag-model", "--mode", "read-only", "--run-token-budget", "12000", "fix", "this"}, func(key string) string { return env[key] }, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.model != "flag-model" || cfg.dialect != openai.DialectDeepSeek || cfg.key != "private-key" || cfg.mode != tool.ModeReadOnly || cfg.prompt != "fix this" || cfg.cwd != root || cfg.runTokenBudget != 12000 {
		t.Fatal("incorrect configuration precedence")
	}
	for _, args := range [][]string{
		{"--provider", "unknown", "x"},
		{"--mode", "unknown", "x"},
		{"--cwd", filepath.Join(root, "missing"), "x"},
		{"--api-key", "x"},
		{"--context-bytes", "0", "x"},
	} {
		if _, err := parseConfig(args, func(key string) string { return env[key] }, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted invalid args: %v", args)
		}
	}
}

func TestC002_KeySelectionAndHelp(t *testing.T) {
	get := func(key string) string {
		if key == "DEEPSEEK_API_KEY" {
			return "private-key"
		}
		return ""
	}
	cfg, err := parseConfig([]string{"--provider", "deepseek", "x"}, get, &bytes.Buffer{})
	if err != nil || cfg.model != "deepseek-flash" || cfg.mode != tool.ModeDefault {
		t.Fatalf("configuration error: %v", err)
	}
	if _, err := parseConfig([]string{"--provider", "openai", "--model", "m", "x"}, get, &bytes.Buffer{}); err == nil {
		t.Fatal("wrong provider key accepted")
	}
	var out, diagnostics bytes.Buffer
	if code := RunCLI(context.Background(), []string{"--help"}, &out, &diagnostics); code != 0 || !strings.Contains(diagnostics.String(), "--cwd") {
		t.Fatalf("help exit code=%d", code)
	}
}

func TestC003_StreamingAndCancellation(t *testing.T) {
	cfg := config{cwd: t.TempDir(), prompt: "hello", mode: tool.ModeDefault}
	p := &scripted.Provider{Events: []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "Hello "},
		{Type: provider.EventTextDelta, Text: "world\x1b[2J"},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
	}}
	var out, diagnostics bytes.Buffer
	if err := runPrompt(context.Background(), cfg, p, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if out.String() != "Hello world[2J\n" || strings.ContainsRune(out.String(), '\x1b') {
		t.Fatalf("unexpected terminal output: %q", out.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runPrompt(ctx, cfg, p, &out, &diagnostics); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}

func TestC004_DefaultDeniesMutation(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defs := reg.Definitions()
	user := provider.UserMessage("write")
	call := provider.ToolCall{ID: "c", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
	assistant := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: call}}}
	result := provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: "c", Content: "permission denied: approval required", IsError: true}}}}
	p := scripted.NewSequence(
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{user}, Tools: defs}, Events: []provider.StreamEvent{
			{Type: provider.EventToolCallStart, CallID: "c", Name: "write"},
			{Type: provider.EventToolArgumentsDelta, CallID: "c", Text: call.ArgumentsJSON},
			{Type: provider.EventToolCallEnd, CallID: "c"},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls},
		}},
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{user, assistant, result}, Tools: defs}, Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}},
	)
	var out, diagnostics bytes.Buffer
	if err := runPrompt(context.Background(), config{cwd: root, prompt: "write", mode: tool.ModeDefault}, p, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "a.txt"))
	if err != nil || string(data) != "old" || !strings.Contains(diagnostics.String(), "denied") {
		t.Fatal("default mode did not deny write")
	}
}

func TestC005_ChildEnvironment(t *testing.T) {
	got := childEnvironment([]string{"PATH=/bin", "OPENAI_API_KEY=secret", "deepseek_api_key=secret", "GOCODE_MODEL=m", "OTHER=x"})
	if !reflect.DeepEqual(got, []string{"PATH=/bin", "GOCODE_MODEL=m", "OTHER=x"}) {
		t.Fatal("provider credentials inherited")
	}
}

func TestC006_ShellDoesNotInheritProviderKeys(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "private-openai-key")
	t.Setenv("DEEPSEEK_API_KEY", "private-deepseek-key")
	t.Setenv("GOCODE_TEST_CHILD", "present")
	root := t.TempDir()
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	command := `if [ -z "${OPENAI_API_KEY+x}${DEEPSEEK_API_KEY+x}" ] && [ "$GOCODE_TEST_CHILD" = present ]; then exit 0; else exit 7; fi`
	if runtime.GOOS == "windows" {
		command = `if ((Test-Path Env:OPENAI_API_KEY) -or (Test-Path Env:DEEPSEEK_API_KEY) -or ($env:GOCODE_TEST_CHILD -ne 'present')) { exit 7 }; exit 0`
	}
	raw, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	call := provider.ToolCall{ID: "shell-1", Name: "shell", ArgumentsJSON: string(raw)}
	user := provider.UserMessage("check environment")
	assistant := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: call}}}
	result := provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{
		CallID: call.ID, Content: `{"stdout":"","stderr":"","exit_code":0,"truncated":false,"timed_out":false}`,
	}}}}
	p := scripted.NewSequence(
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{user}, Tools: reg.Definitions()}, Events: []provider.StreamEvent{
			{Type: provider.EventToolCallStart, CallID: call.ID, Name: call.Name},
			{Type: provider.EventToolArgumentsDelta, CallID: call.ID, Text: call.ArgumentsJSON},
			{Type: provider.EventToolCallEnd, CallID: call.ID},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls},
		}},
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{user, assistant, result}, Tools: reg.Definitions()}, Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}},
	)
	var out, diagnostics bytes.Buffer
	err = runPrompt(context.Background(), config{cwd: root, prompt: "check environment", mode: tool.ModeFullAccess}, p, &out, &diagnostics)
	if err != nil || p.Verify() != nil {
		t.Fatalf("child environment check failed: %v", err)
	}
	if !strings.Contains(diagnostics.String(), "Warning: full-access") || strings.Contains(diagnostics.String(), "private-") {
		t.Fatal("missing warning or exposed key")
	}
}

type brokenOutput struct{}

func (brokenOutput) Write([]byte) (int, error) {
	return 0, errors.New("output unavailable")
}

func TestC007_OutputFailureStopsRun(t *testing.T) {
	p := &scripted.Provider{Events: []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "hello"},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
	}}
	err := runPrompt(context.Background(), config{cwd: t.TempDir(), prompt: "x", mode: tool.ModeDefault}, p, brokenOutput{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "output unavailable") {
		t.Fatal("output failure must stop run")
	}
}

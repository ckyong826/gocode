package client

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestC001_Config(t *testing.T) {
	env := map[string]string{
		"GOCODE_PROVIDER":  "deepseek",
		"GOCODE_MODEL":     "environment-model",
		"DEEPSEEK_API_KEY": "private-key",
	}
	root := t.TempDir()
	cfg, err := parseConfig([]string{"--cwd", root, "--model", "flag-model", "--mode", "read-only", "fix", "this"}, func(key string) string { return env[key] }, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.model != "flag-model" || cfg.dialect != openai.DialectDeepSeek || cfg.key != "private-key" || cfg.mode != tool.ModeReadOnly || cfg.prompt != "fix this" || cfg.cwd != root {
		t.Fatal("incorrect configuration precedence")
	}
	for _, args := range [][]string{
		{"--provider", "unknown", "x"},
		{"--mode", "unknown", "x"},
		{"--cwd", filepath.Join(root, "missing"), "x"},
		{"--api-key", "x"},
		{},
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

package client

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestC019_MarkdownAndReasoningTranscript(t *testing.T) {
	var tr transcript
	tr.add(entryReasoning, "provider ")
	tr.add(entryReasoning, "reasoning")
	tr.add(entryAnswer, "**bold")
	tr.add(entryAnswer, "**")
	tr.requestTool(provider.ToolCall{ID: "read-1", Name: "read", ArgumentsJSON: `{"path":"a.txt"}`})
	tr.finishTool("read-1", "succeeded", "first line\nsecond line")
	detailed := ansi.Strip(strings.Join(tr.lines(80, true), "\n"))
	if !strings.Contains(detailed, "Provider reasoning:") || !strings.Contains(detailed, "provider reasoning") ||
		!strings.Contains(detailed, "bold") || strings.Contains(detailed, "**bold**") || !strings.Contains(detailed, "second line") ||
		!strings.Contains(detailed, "a.txt") {
		t.Fatalf("incorrect detailed transcript: %q", detailed)
	}
	compact := ansi.Strip(strings.Join(tr.lines(80, false), "\n"))
	if !strings.Contains(compact, "Ctrl+O") || strings.Contains(compact, "Provider reasoning:") || !strings.Contains(compact, "a.txt") {
		t.Fatalf("incorrect compact transcript: %q", compact)
	}
	if len(tr.entries) != 3 {
		t.Fatal("stream deltas not coalesced")
	}
}

func TestC020_RendererControlSafety(t *testing.T) {
	raw := "text\x1b[2J\x1b]52;c;secret\x07\x1b[31mred\x1b[0m"
	got := safeStyled(raw)
	if strings.Contains(got, "\x1b[2J") || strings.Contains(got, "\x1b]") || strings.Contains(got, "secret") || !strings.Contains(got, "\x1b[31mred") {
		t.Fatalf("unsafe renderer output: %q", got)
	}
	var tr transcript
	tr.add(entryAnswer, strings.Repeat("x", maxDisplayRunes+1))
	if tr.size > maxDisplayRunes || !tr.truncated {
		t.Fatal("display budget exceeded")
	}
}

func TestC021_ActivityAndStaleTick(t *testing.T) {
	m := &terminalModel{width: 80, height: 24}
	run := &runHandle{}
	m.run = run
	m.Update(nextEvent{run: run, event: clientEvent{agent: agent.AgentEvent{Type: agent.ModelStarted}}})
	if m.activity != "Waiting for model" {
		t.Fatal("incorrect model activity")
	}
	m.Update(nextEvent{run: run, event: clientEvent{agent: agent.AgentEvent{Type: agent.ReasoningDelta, Text: "reason"}}})
	if m.activity != "Thinking" {
		t.Fatal("thinking event not distinguished")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	if !m.verbose {
		t.Fatal("detail toggle failed")
	}
	m.Update(spinnerTick{run: &runHandle{}})
	if m.frame != 0 {
		t.Fatal("stale spinner tick applied")
	}
	_, cmd := m.Update(spinnerTick{run: run})
	if m.frame != 1 || cmd == nil {
		t.Fatal("active spinner did not advance")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.Update(nextEvent{run: run, event: clientEvent{approval: &approvalRequest{ctx: ctx}}})
	if m.approval != nil {
		t.Fatal("stale approval shown")
	}
}

func TestC029_ToolOutputCorrelatedAndReconciled(t *testing.T) {
	var tr transcript
	tr.requestTool(provider.ToolCall{ID: "a", Name: "shell", ArgumentsJSON: "{}"})
	tr.requestTool(provider.ToolCall{ID: "b", Name: "shell", ArgumentsJSON: "{}"})
	tr.toolOutput(tool.OutputDelta{CallID: "a", Stream: "stdout", Text: "part"})
	tr.toolOutput(tool.OutputDelta{CallID: "b", Stream: "stderr", Text: "other"})
	tr.toolOutput(tool.OutputDelta{CallID: "a", Stream: "stderr", Text: "warning"})
	tr.toolOutput(tool.OutputDelta{CallID: "a", Stream: "stdout", Text: "ial"})
	live := ansi.Strip(strings.Join(tr.lines(80, true), "\n"))
	if !strings.Contains(live, "stdout: partial") || !strings.Contains(live, "stderr: warning") || !strings.Contains(live, "stderr: other") {
		t.Fatalf("stream identity lost: %s", live)
	}
	raw, err := json.Marshal(tool.ShellResult{Stdout: "partial-final", Stderr: "warning"})
	if err != nil {
		t.Fatal(err)
	}
	tr.finishTool("a", "succeeded", string(raw))
	tr.toolOutput(tool.OutputDelta{CallID: "a", Stream: "stdout", Text: "stale"})
	got := ansi.Strip(strings.Join(tr.lines(80, true), "\n"))
	if len(tr.entries) != 2 || strings.Count(got, "partial") != 1 || strings.Count(got, "warning") != 1 ||
		!strings.Contains(got, "stdout: partial-final") || strings.Contains(got, "stale") {
		t.Fatalf("duplicate or stale output: %s", got)
	}
	tr.interruptTools()
	if !strings.Contains(strings.Join(tr.lines(80, true), "\n"), "final outcome unavailable") {
		t.Fatal("unfinished call not marked interrupted")
	}
	if tr.size != tr.entries[0].size()+tr.entries[1].size() {
		t.Fatal("transcript accounting drift")
	}
}

func TestC030_ToolDisplayBounded(t *testing.T) {
	var tr transcript
	tr.add(entryAnswer, strings.Repeat("x", maxDisplayRunes))
	tr.requestTool(provider.ToolCall{ID: "s", Name: "shell", ArgumentsJSON: strings.Repeat("a", maxDisplayRunes)})
	tr.toolOutput(tool.OutputDelta{CallID: "s", Stream: "stdout", Text: strings.Repeat("o", maxDisplayRunes)})
	tr.toolOutput(tool.OutputDelta{CallID: "s", Stream: "stderr", Text: strings.Repeat("e", maxDisplayRunes)})
	if tr.size > maxDisplayRunes || !tr.truncated || tr.entries[len(tr.entries)-1].execution.id != "s" {
		t.Fatal("active tool display exceeded budget or disappeared")
	}
}

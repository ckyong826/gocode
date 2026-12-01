package client

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/ckyong826/gocode/internal/agent"
)

func TestC019_MarkdownAndReasoningTranscript(t *testing.T) {
	var tr transcript
	tr.add(entryReasoning, "provider ")
	tr.add(entryReasoning, "reasoning")
	tr.add(entryAnswer, "**bold")
	tr.add(entryAnswer, "**")
	tr.add(entryTool, "read {\"path\":\"a.txt\"}")
	tr.add(entryOutput, "first line\nsecond line")
	detailed := ansi.Strip(strings.Join(tr.lines(80, true), "\n"))
	if !strings.Contains(detailed, "Provider reasoning:") || !strings.Contains(detailed, "provider reasoning") ||
		!strings.Contains(detailed, "bold") || strings.Contains(detailed, "**bold**") || !strings.Contains(detailed, "second line") ||
		!strings.Contains(detailed, "a.txt") {
		t.Fatalf("incorrect detailed transcript: %q", detailed)
	}
	compact := ansi.Strip(strings.Join(tr.lines(80, false), "\n"))
	if !strings.Contains(compact, "Ctrl+O") || strings.Contains(compact, "Provider reasoning:") || strings.Contains(compact, "a.txt") {
		t.Fatalf("incorrect compact transcript: %q", compact)
	}
	if len(tr.entries) != 4 {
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

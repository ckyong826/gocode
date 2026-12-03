package client

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
	"github.com/muesli/termenv"
)

func TestStreamingMarkdownLayout(t *testing.T) {
	profile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	t.Cleanup(func() { lipgloss.SetColorProfile(profile) })
	m := &terminalModel{width: 54, height: 24, run: &runHandle{}}
	for _, chunk := range []string{"## Re", "sult\n\n- Use **bo", "ld** and `go test`.\n\n```go\nfunc run() {\n"} {
		m.Update(nextEvent{run: m.run, event: clientEvent{agent: agent.AgentEvent{Type: agent.TextDelta, Text: chunk}}})
	}
	m.Update(spinnerTick{run: m.run})
	lines := m.transcript.lines(52, false)
	plain := ansi.Strip(strings.Join(lines, "\n"))
	if len(lines) == 0 || ansi.Strip(lines[0]) != "Result" || !strings.Contains(plain, "• Use bold and go test.") ||
		!strings.Contains(plain, "func run() {") || strings.Contains(plain, "```") {
		t.Fatalf("unexpected streaming Markdown layout: %q", plain)
	}
	m.Update(nextEvent{run: m.run, event: clientEvent{agent: agent.AgentEvent{Type: agent.TextDelta, Text: "    println(\"你好\")\n}\n```"}}})
	m.Update(nextEvent{run: m.run, event: clientEvent{agent: agent.AgentEvent{Type: agent.ModelCompleted}}})
	lines = m.transcript.lines(18, false)
	plain = ansi.Strip(strings.Join(lines, "\n"))
	if !strings.Contains(strings.ReplaceAll(plain, "\n", ""), "你好") || !strings.Contains(plain, "    println") || !strings.HasSuffix(plain, "}") {
		t.Fatalf("final delta lost or code corrupted: %q", plain)
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > 18 || strings.HasSuffix(ansi.Strip(line), " ") {
			t.Fatalf("unexpected Markdown row width or padding: %q", line)
		}
	}
	wrapped := markdownLines("\x1b[1mabcdefgh\x1b[0m", 4)
	if len(wrapped) != 2 || wrapped[1] != "\x1b[1mefgh\x1b[0m" || !strings.HasSuffix(wrapped[0], "\x1b[0m") {
		t.Fatalf("wrapped styles must survive clip and reset: %q", wrapped)
	}
}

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

func TestShellDiagnosticsKeepFinalErrorAndReportOnlyKnownExit(t *testing.T) {
	for _, tc := range []struct{ content, want, absent string }{
		{`{"exit_code":7,"stderr":"phase one\nphase two\nphase three\nphase four\npermission denied"}`, "permission denied", "phase one"},
		{`{"exit_code":-1,"failure":"launch"}`, "launch", "exit -1"},
		{`{"message":"could not start"}`, "could not start", "exit 0"},
	} {
		var tr transcript
		tr.requestTool(provider.ToolCall{ID: "cmd", Name: "shell", ArgumentsJSON: `{"command":"go test"}`})
		tr.finishTool("cmd", "failed", tc.content)
		got := tr.entries[0].execution.render(false)
		if !strings.Contains(got, tc.want) || strings.Contains(got, tc.absent) {
			t.Fatalf("unexpected diagnostic: %s", got)
		}
	}
}

func TestTerminalPalettePreservesCodeAcrossProfiles(t *testing.T) {
	prevProfile, prevDark := lipgloss.ColorProfile(), lipgloss.HasDarkBackground()
	t.Cleanup(func() { lipgloss.SetColorProfile(prevProfile); lipgloss.SetHasDarkBackground(prevDark) })
	for _, profile := range []termenv.Profile{termenv.TrueColor, termenv.ANSI256, termenv.Ascii} {
		var light string
		for _, dark := range []bool{false, true} {
			lipgloss.SetColorProfile(profile)
			lipgloss.SetHasDarkBackground(dark)
			var tr transcript
			tr.add(entryAnswer, "```go\nfunc hello() {}\n```")
			raw := strings.Join(tr.lines(48, false), "\n")
			if profile == termenv.Ascii && raw != ansi.Strip(raw) {
				t.Fatalf("monochrome code emitted terminal styling: %q", raw)
			}
			if !strings.Contains(ansi.Strip(raw), "func hello() {}") {
				t.Fatalf("code lost: %q", raw)
			}
			if dark && profile != termenv.Ascii && light == raw {
				t.Fatalf("identical profile %v: %q", profile, raw)
			}
			if !dark {
				light = raw
			}
		}
	}
}

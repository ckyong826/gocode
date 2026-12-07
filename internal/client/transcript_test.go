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

func TestNativeToolRowsSummarizeSuccessfulResults(t *testing.T) {
	for _, tc := range []struct {
		name, args, result, action, summary, hidden string
	}{
		{"read", `{"path":"internal/client/tui.go"}`, "package client\nfunc run() {}\n", "Read internal/client/tui.go", "Read 2 lines", "package client"},
		{"read", `{"path":"empty.txt"}`, "", "Read empty.txt", "Read 0 lines", ""},
		{"list", `{"path":"."}`, "file \"main.go\"\ndirectory \"internal\"\n[listing truncated]\n", "List .", "Listed 2 entries · listing truncated", "main.go"},
		{"search", `{"path":"internal","query":"func"}`, "a.go:1: func a() {}\nb.go:2: func b() {}\n", `Search "func" in internal`, "Found 2 matching lines", "a.go:1"},
		{"search", `{"path":".","query":"missing"}`, "No matches in searched text files.\n[search truncated; narrow directory or query]\n", `Search "missing" in .`, "Found 0 matching lines · search truncated", "No matches in searched text files."},
		{"write", `{"path":"a.txt","content":"hello"}`, "file written", "Write a.txt", "File written", ""},
		{"edit", `{"path":"a.txt","old_text":"hello","new_text":"world"}`, "file edited", "Edit a.txt", "File edited", ""},
	} {
		t.Run(tc.name+"/"+tc.summary, func(t *testing.T) {
			var tr transcript
			tr.requestTool(provider.ToolCall{ID: "call", Name: tc.name, ArgumentsJSON: tc.args})
			before := ansi.Strip(strings.Join(tr.lines(100, false), "\n"))
			if !strings.Contains(before, "● "+tc.action) || !strings.Contains(before, "requested") {
				t.Fatalf("missing pending action: %q", before)
			}
			tr.finishTool("call", "succeeded", tc.result)
			compact := ansi.Strip(strings.Join(tr.lines(100, false), "\n"))
			if len(tr.entries) != 1 || !strings.Contains(compact, "● "+tc.action) || !strings.Contains(compact, "└ "+tc.summary) {
				t.Fatalf("unexpected completed action: %q", compact)
			}
			if tc.hidden != "" && strings.Contains(compact, tc.hidden) {
				t.Fatalf("compact row leaked verbose result: %q", compact)
			}
			details := ansi.Strip(strings.Join(tr.lines(100, true), "\n"))
			if !strings.Contains(details, "arguments: ") || (tc.hidden != "" && !strings.Contains(details, tc.hidden)) {
				t.Fatalf("details lost original data: %q", details)
			}
			for _, line := range tr.lines(18, true) {
				if ansi.StringWidth(line) > 18 {
					t.Fatalf("tool row exceeds narrow width: %q", line)
				}
			}
		})
	}
}

func TestToolRowsKeepDenialsFailuresAndUnknownResultsVisible(t *testing.T) {
	for _, tc := range []struct{ name, status, content, want string }{
		{"read", "failed", "file not found", "file not found"},
		{"edit", "denied", "permission denied: preserve user changes", "preserve user changes"},
		{"read", "cancelled", "", "cancelled"},
		{"custom", "succeeded", "custom result", "custom result"},
	} {
		var tr transcript
		tr.requestTool(provider.ToolCall{ID: "call", Name: tc.name, ArgumentsJSON: `{"path":"a.txt"}`})
		tr.finishTool("call", tc.status, tc.content)
		got := ansi.Strip(strings.Join(tr.lines(80, false), "\n"))
		if !strings.Contains(got, tc.want) || !strings.Contains(got, tc.status) || strings.Contains(got, "Read 0 lines") {
			t.Fatalf("unexpected outcome: %q", got)
		}
	}
}

func TestRunRowReplacesLiveOutputAndRetainsFailure(t *testing.T) {
	var tr transcript
	tr.requestTool(provider.ToolCall{ID: "run", Name: "shell", ArgumentsJSON: `{"command":"go test ./..."}`})
	tr.toolOutput(tool.OutputDelta{CallID: "run", Stream: "stdout", Text: "temporary output"})
	live := ansi.Strip(strings.Join(tr.lines(80, false), "\n"))
	if !strings.Contains(live, "● Run go test ./...") || !strings.Contains(live, "running") || !strings.Contains(live, "temporary output") {
		t.Fatalf("unexpected running row: %q", live)
	}
	tr.finishTool("run", "failed", `{"stdout":"test finished","stderr":"failure detail","exit_code":1}`)
	done := ansi.Strip(strings.Join(tr.lines(80, false), "\n"))
	if len(tr.entries) != 1 || !strings.Contains(done, "failed · exit 1") || !strings.Contains(done, "stderr: failure detail") || strings.Contains(done, "temporary output") {
		t.Fatalf("unexpected final row: %q", done)
	}
}

func TestLiveToolOutputKeepsRecentTextAfterLimit(t *testing.T) {
	var tr transcript
	tr.requestTool(provider.ToolCall{ID: "s", Name: "shell", ArgumentsJSON: "{}"})
	for _, stream := range []string{"stdout", "stderr"} {
		tr.toolOutput(tool.OutputDelta{CallID: "s", Stream: stream, Text: "old marker\n" + strings.Repeat("界", 32<<10)})
		tr.toolOutput(tool.OutputDelta{CallID: "s", Stream: stream, Text: "\nlatest " + stream + "\n"})
	}
	x := tr.entries[0].execution
	for _, stream := range []string{x.stdout, x.stderr} {
		if strings.Contains(stream, "old marker") || !strings.HasPrefix(stream, "…") || len([]rune(stream)) > 32<<10 {
			t.Fatal("live output should retain a bounded tail")
		}
	}
	if !strings.Contains(x.stdout, "latest stdout") || !strings.Contains(x.stderr, "latest stderr") || !tr.truncated {
		t.Fatal("recent live output was discarded")
	}
	tr.finishTool("s", "succeeded", `{"stdout":"canonical result","exit_code":0}`)
	if x.stdout != "canonical result" || x.stderr != "" {
		t.Fatal("final result must replace provisional stream")
	}
}

func TestIncrementalMarkdownParity(t *testing.T) {
	doc := "## Overview\n\nParagraph one with **bold** and `inline code`.\n\n- First bullet\n- Second bullet\n\n```go\nfunc hello() {\n\n    println(\"hi\")\n}\n```\n\nFinal paragraph here.\n"
	var trStream, trFull transcript
	for i := 0; i < len(doc); i += 17 {
		end := min(len(doc), i+17)
		trStream.add(entryAnswer, doc[i:end])
		_ = trStream.lines(60, false)
	}
	trFull.add(entryAnswer, doc)
	got := ansi.Strip(strings.Join(trStream.lines(60, false), "\n"))
	trFull.lines(60, false)
	if trStream.entries[0].committedLen == 0 {
		t.Fatal("expected incremental markdown split to cache committed prefix")
	}
	// Verify full content preserved and formatted identically to non-split render
	rendered, err := trStream.renderer.Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := ansi.Strip(strings.Join(markdownLines(rendered, 60), "\n"))
	if got != want {
		t.Fatalf("incremental markdown mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func BenchmarkTranscriptStreaming(b *testing.B) {
	chunk := "## Section\n\nSome markdown text with **bold**, *italic*, and `code` tokens.\n\n"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		var tr transcript
		for j := 0; j < 40; j++ {
			tr.add(entryAnswer, chunk)
			_ = tr.lines(80, false)
		}
	}
}

package client

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	sessionstore "github.com/ckyong826/gocode/internal/session"
	"github.com/ckyong826/gocode/internal/session/journal"
	"github.com/ckyong826/gocode/internal/tool"
)

func BenchmarkConversationFrameLargeDraft(b *testing.B) {
	m := &terminalModel{width: 90, height: 28, input: []rune(strings.Repeat("context ", 7500))}
	m.cursor = len(m.input)
	for i := range 500 {
		m.appendLog(fmt.Sprintf("activity %d", i))
	}
	m.View()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(m.View()) == 0 {
			b.Fatal("empty frame")
		}
	}
}

func TestConversationScrollKeepsDraftAndPosition(t *testing.T) {
	m := &terminalModel{width: 80, height: 12, input: []rune("draft"), cursor: 3,
		inputHistory: []string{"previous prompt"}, historyIndex: 1}
	for i := range 20 {
		m.appendLog(fmt.Sprintf("row %02d", i))
	}
	if !strings.Contains(m.View(), "row 19") {
		t.Fatal("conversation should start at the latest output")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp})
	layout := m.conversationLayout()
	rows, start := layout.rows, layout.start
	if start != 20-rows-4 || string(m.input) != "draft" || m.cursor != 3 || m.historyIndex != 1 {
		t.Fatalf("scroll changed the draft or moved to the wrong row: start=%d draft=%q", start, m.input)
	}
	m.appendLog("new output")
	if got := m.conversationLayout().start; got != start {
		t.Fatalf("new output moved scrolled view from %d to %d", start, got)
	}
	for range 5 {
		m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	}
	if view := m.View(); !strings.Contains(view, "row 00") || !strings.Contains(view, "row 01") {
		t.Fatalf("scrolling to the top should leave a full page visible: %q", view)
	}
	for range 5 {
		m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	}
	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown})
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.scroll != 0 || !strings.Contains(m.View(), "new output") {
		t.Fatal("scrolling to the bottom did not resume following the conversation")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyUp, Alt: true})
	if string(m.input) != "previous prompt" || m.scroll != 0 {
		t.Fatal("Alt+Up should recall a prompt without scrolling")
	}
}

func TestWheelAnchorDuringStreamedMarkdown(t *testing.T) {
	m := &terminalModel{width: 64, height: 18, run: &runHandle{}}
	stream := func(text string) {
		m.Update(nextEvent{run: m.run, event: clientEvent{agent: agent.AgentEvent{Type: agent.TextDelta, Text: text}}})
		m.Update(spinnerTick{run: m.run})
	}
	var list strings.Builder
	for i := range 40 {
		fmt.Fprintf(&list, "- Item %02d\n", i)
	}
	stream(list.String())
	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp})
	before := m.conversationLayout()
	top := before.lines[before.start]
	typeText(m, "next draft")
	stream("\n```go\nfunc main() {\n")
	stream("}\n```\n\nFinished.")
	after := m.conversationLayout()
	if after.lines[after.start] != top || m.scroll == 0 {
		t.Fatal("stream moved the first visible list item")
	}
	for range 12 {
		m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown})
	}
	if m.scroll != 0 || !strings.Contains(m.View(), "Finished.") || string(m.input) != "next draft" {
		t.Fatal("wheel did not restore the latest response with the draft intact")
	}
}

func TestC015_TUIApprovalStreamingAndResume(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := sessionstore.Create(filepath.Join(home, "sessions"), root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := writeSequence(t, root, true)
	m := &terminalModel{ctx: context.Background(), cfg: config{home: home, cwd: root, mode: tool.ModeDefault, model: "test", contextBytes: agent.DefaultContextBytes}, p: p, session: s, width: 80, height: 24}
	m.restoreView()
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("write")})
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	awaitLocalIO(t, m, cmd)
	if m.run == nil {
		t.Fatal("submit did not start worker")
	}
	run := m.run
	defer run.Cancel()
	var approved bool
	for m.run != nil {
		e, ok := nextClientEvent(t, run)
		_, cmd := m.Update(nextEvent{run: run, event: e, done: !ok})
		if !ok {
			awaitLocalIO(t, m, cmd)
		}
		if m.approval != nil {
			if !strings.Contains(m.View(), "Approval required") || !strings.Contains(m.View(), "a.txt") {
				t.Fatal("missing approval details")
			}
			m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
			approved = true
		}
	}
	if !approved || p.Verify() != nil || len(s.History()) != 4 || !strings.Contains(m.View(), "done") {
		t.Fatalf("client failed: approved=%v history=%d script=%v", approved, len(s.History()), p.Verify())
	}
	if data, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(data) != "new" {
		t.Fatal("approved write not applied")
	}
	id := s.ID()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	restored, err := sessionstore.Resume(filepath.Join(home, "sessions"), root, id)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if len(restored.History()) != 4 || restored.History()[2].Content[0].Result.CallID != "w" {
		t.Fatal("session lost tool result")
	}
}

func TestC016_TUIMultilineCommandsAndCancel(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	s, err := sessionstore.Create(filepath.Join(home, "sessions"), root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := &terminalModel{ctx: context.Background(), cfg: config{home: home, cwd: root, mode: tool.ModeDefault, model: "test", contextBytes: agent.DefaultContextBytes}, session: s, width: 80, height: 24}
	m.restoreView()
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("line one")})
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlJ})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("line two")})
	if string(m.input) != "line one\nline two" {
		t.Fatalf("multiline input=%q", string(m.input))
	}
	m.input, m.cursor = []rune("/help"), 5
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.run != nil || !strings.Contains(strings.Join(m.transcript.lines(80, true), "\n"), "/resume [ID]") {
		t.Fatal("/help should display local commands including the optional resume ID")
	}
	awaitLocalIO(t, m, m.command("/new"))
	defer m.session.Close()
	if m.session.ID() == s.ID() {
		t.Fatal("/new did not create session")
	}
	awaitLocalIO(t, m, m.command("/resume "+s.ID()))
	defer m.session.Close()
	if m.session.ID() != s.ID() {
		t.Fatal("/resume did not restore session")
	}
	m.p = writeSequence(t, root, false)
	m.input, m.cursor = []rune("write"), 5
	awaitLocalIO(t, m, m.submit())
	run := m.run
	if run == nil {
		t.Fatal("run not started")
	}
	defer run.Cancel()
	for m.approval == nil {
		e, ok := nextClientEvent(t, run)
		if !ok {
			t.Fatal("no approval request")
		}
		m.Update(nextEvent{run: run, event: e})
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	for m.run != nil {
		e, ok := nextClientEvent(t, run)
		_, cmd := m.Update(nextEvent{run: run, event: e, done: !ok})
		if !ok {
			awaitLocalIO(t, m, cmd)
		}
	}
	if !m.session.Interrupted() || len(m.session.History()) != 0 {
		t.Fatal("cancelled turn was committed")
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("cancelled approval executed")
	}
}

func TestC017_OneShotResumeIncludesInstructions(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("project rules"), 0600); err != nil {
		t.Fatal(err)
	}
	instructions, err := tool.LoadInstructions(home, root)
	if err != nil {
		t.Fatal(err)
	}
	r, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	system := provider.Message{Role: provider.RoleSystem, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: instructions}}}
	p := scripted.NewSequence(
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{system, provider.UserMessage("first")}, Tools: r.Definitions()}, Events: []provider.StreamEvent{
			{Type: provider.EventReasoningDelta, Text: "provider reasoning"},
			{Type: provider.EventTextDelta, Text: "answer"},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
		}},
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{system, provider.UserMessage("first"), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentReasoning, Text: "provider reasoning"}, {Kind: provider.ContentText, Text: "answer"}}}, provider.UserMessage("second")}, Tools: r.Definitions()}, Events: []provider.StreamEvent{
			{Type: provider.EventTextDelta, Text: "continued"},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
		}},
	)
	cfg := config{cwd: root, home: home, prompt: "first", mode: tool.ModeReadOnly}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out, diagnostics bytes.Buffer
	if err := runClient(ctx, cfg, p, &out, &diagnostics); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "sessions")
	id, err := sessionstore.Latest(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(dir, id+".main.journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	promptLine, afterPrompt, _ := bytes.Cut(saved, []byte{'\n'})
	responseLine, terminalLine, _ := bytes.Cut(afterPrompt, []byte{'\n'})
	record, err := journal.DecodeRecord(promptLine)
	if err != nil || record.Kind != journal.KindAcceptedInput || record.SessionID != id ||
		record.Input == nil || record.Input.Text != cfg.prompt {
		t.Fatalf("accepted prompt record = %+v, %v", record, err)
	}
	response, err := journal.DecodeRecord(responseLine)
	if err != nil || response.Kind != journal.KindCompletedResponse || response.TaskID != record.TaskID ||
		response.Response == nil || len(response.Response.Content) != 1 ||
		response.Response.Content[0] != (provider.ContentBlock{Kind: provider.ContentText, Text: "answer"}) {
		t.Fatalf("completed response = %+v, %v, want assistant text without private reasoning", response.Response, err)
	}
	terminal, err := journal.DecodeRecord(terminalLine)
	if err != nil || terminal.Kind != journal.KindTerminal || terminal.TaskID != record.TaskID ||
		terminal.Terminal == nil || terminal.Terminal.Status != journal.TerminalCompleted {
		t.Fatalf("terminal record = %+v, %v, want completed", terminal, err)
	}
	cfg.prompt, cfg.latest = "second", true
	if err := runClient(ctx, cfg, p, &out, &diagnostics); err != nil || p.Verify() != nil || !strings.Contains(out.String(), "continued") {
		t.Fatalf("resume failed: %v %v", err, p.Verify())
	}
	afterResume, err := os.ReadFile(filepath.Join(dir, id+".main.journal.jsonl"))
	if err != nil || !bytes.HasPrefix(afterResume, saved) || bytes.Count(afterResume, []byte{'\n'}) != 6 {
		t.Fatalf("resume did not append a complete second turn: %v", err)
	}
}

func TestC018_SettingsPrecedence(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"provider":"deepseek","model":"file-model","context_bytes":4096,"mode":"read-only"}`), 0600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"GOCODE_HOME": home, "GOCODE_MODEL": "env-model", "DEEPSEEK_API_KEY": "test-key"}
	cfg, err := parseConfig([]string{"--model", "flag-model"}, func(key string) string { return env[key] }, &bytes.Buffer{})
	if err != nil || cfg.dialect != openai.DialectDeepSeek || cfg.model != "flag-model" || cfg.mode != tool.ModeReadOnly || cfg.contextBytes != 4096 {
		t.Fatalf("settings precedence: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"api_key":"secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := parseConfig(nil, func(key string) string { return env[key] }, &bytes.Buffer{}); err == nil {
		t.Fatal("plaintext key configuration accepted")
	}
}

func awaitLocalIO(t *testing.T, m *terminalModel, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil || m.io == nil {
		t.Fatal("expected a local I/O task")
	}
	select {
	case <-m.io.done:
		m.Update(cmd())
	case <-time.After(10 * time.Second):
		m.io.cancel()
		t.Fatal("local I/O task did not finish")
	}
}

func TestC028_LocalIODoesNotBlockUpdate(t *testing.T) {
	m := &terminalModel{ctx: context.Background(), width: 80, height: 24}
	release := make(chan struct{})
	cmd := m.startIO(ioSwitch, func(ctx context.Context) localIOResult {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return localIOResult{}
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if m.width != 100 || m.height != 30 {
		t.Fatal("UI stopped processing resize during local I/O")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	awaitLocalIO(t, m, cmd)
	if m.io != nil || m.cancelling {
		t.Fatal("cancelled I/O state not cleared")
	}
	close(release)
}

// Run the compiled client test binary directly in a terminal to exercise
// Bubble Tea input, rendering, tool approval and persistence without credentials.
func TestInteractiveWriteFixture(t *testing.T) {
	mode := os.Getenv("GOCODE_PTY_WRITE_FIXTURE")
	if mode != "1" && mode != "deny" && mode != "search" && mode != "read" && mode != "shell" && mode != "shell-deny" && mode != "shell-cancel" && mode != "feedback" {
		t.Skip("requires interactive PTY")
	}
	home, root := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := sessionstore.Create(filepath.Join(home, "sessions"), root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var p *scripted.Sequence
	switch mode {
	case "feedback":
		p = singleToolSequence(t, root, provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}, "permission denied: inspect first", true)
	case "shell-cancel":
		reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
		if err != nil {
			t.Fatal(err)
		}
		call := provider.ToolCall{ID: "sh", Name: "shell", ArgumentsJSON: `{"command":"seq 1 20000; sleep 10; echo unexpected > a.txt"}`}
		if runtime.GOOS == "windows" {
			call.ArgumentsJSON = `{"command":"1..20000; Start-Sleep -Seconds 45; Set-Content a.txt unexpected"}`
		}
		p = scripted.NewSequence(toolCallTurn(call, reg.Definitions()))
	case "shell", "shell-deny":
		call := provider.ToolCall{ID: "sh", Name: "shell", ArgumentsJSON: `{"command":"echo started; sleep 2; echo diagnostic >&2; exit 7"}`}
		result := `{"stdout":"started\n","stderr":"diagnostic\n","exit_code":7,"truncated":false,"timed_out":false,"failure":"nonzero_exit"}`
		if mode == "shell-deny" {
			result = "permission denied"
		}
		p = singleToolSequence(t, root, call, result, true)
	case "read":
		p = singleToolSequence(t, root, provider.ToolCall{ID: "r", Name: "read", ArgumentsJSON: `{"path":"a.txt"}`}, "old", false)
	case "search":
		p = singleToolSequence(t, root, provider.ToolCall{ID: "s", Name: "search", ArgumentsJSON: `{"path":".","query":"old"}`}, "a.txt:1: old\n", false)
	default:
		p = writeSequence(t, root, mode == "1")
	}
	cfg := config{home: home, cwd: root, mode: tool.ModeDefault, model: "test", contextBytes: agent.DefaultContextBytes}
	if err := runInteractive(context.Background(), cfg, p, s, os.Stdout); err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "a.txt"))
	want := "old"
	if mode == "1" {
		want = "new"
	}
	if err != nil || string(data) != want {
		t.Fatalf("file after decision: %q, %v", data, err)
	}
}

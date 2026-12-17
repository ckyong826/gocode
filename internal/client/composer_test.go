package client

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	sessionstore "github.com/ckyong826/gocode/internal/session"
	"github.com/ckyong826/gocode/internal/tool"
)

func key(m *terminalModel, k tea.KeyType) {
	m.Update(tea.KeyMsg{Type: k})
}

func TestPermissionsClearRequiresExplicitArgument(t *testing.T) {
	id := [32]byte{1}
	m := &terminalModel{sessionGrants: map[[32]byte]bool{id: true}}
	for _, command := range []string{"/permissions", "/permissions typo"} {
		m.command(command)
		if !m.sessionGrants[id] {
			t.Fatalf("%s revoked an approval", command)
		}
	}
	m.command("/permissions clear")
	if m.sessionGrants[id] {
		t.Fatal("approval survived revocation")
	}
}

func typeText(m *terminalModel, text string) {
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)})
}

func TestE201_SlashDiscoveryAndCompletion(t *testing.T) {
	m := &terminalModel{ctx: context.Background(), width: 80, height: 24}
	typeText(m, "/")
	view := ansi.Strip(m.View())
	for _, command := range slashCommands {
		if !strings.Contains(view, command.name) {
			t.Fatalf("missing command %s: %s", command.name, view)
		}
	}
	typeText(m, "re")
	key(m, tea.KeyTab)
	if string(m.input) != "/resume " || m.run != nil || m.io != nil {
		t.Fatalf("completion executed a command or lost argument space: %q", m.input)
	}
	m.input, m.cursor = nil, 0
	typeText(m, "/thinking ")
	typeText(m, "o")
	key(m, tea.KeyDown)
	key(m, tea.KeyTab)
	if string(m.input) != "/thinking off" {
		t.Fatalf("argument completion: %q", m.input)
	}
	m.input, m.cursor = nil, 0
	typeText(m, "/ex")
	key(m, tea.KeyEnter)
	if string(m.input) != "/exit" {
		t.Fatal("partial command should complete, not exit")
	}
	key(m, tea.KeyEsc)
	if string(m.input) != "/exit" || len(m.suggestions()) != 0 {
		t.Fatal("Escape must close menu without deleting draft")
	}
}

func TestE202_MultilineNavigationAndHistoryDraft(t *testing.T) {
	m := &terminalModel{width: 80, height: 24, inputHistory: []string{"previous"}, historyIndex: 1}
	typeText(m, "first\nsecond")
	key(m, tea.KeyUp)
	if m.cursor != 5 || string(m.input) != "first\nsecond" {
		t.Fatalf("up did not navigate multiline input: %d %q", m.cursor, m.input)
	}
	key(m, tea.KeyHome)
	if m.cursor != 0 {
		t.Fatal("home should move to start of current line")
	}
	key(m, tea.KeyDown)
	if m.cursor != 6 {
		t.Fatal("down did not retain visual column")
	}
	m.input, m.cursor = []rune("draft"), 5
	m.Update(tea.KeyMsg{Type: tea.KeyUp, Alt: true})
	if string(m.input) != "previous" {
		t.Fatal("history recall failed")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown, Alt: true})
	if string(m.input) != "draft" || m.cursor != 5 {
		t.Fatal("history recall discarded draft")
	}
}

func TestE203_CompactToolActivityShowsAction(t *testing.T) {
	var tr transcript
	tr.requestTool(provider.ToolCall{ID: "s", Name: "shell", ArgumentsJSON: `{"command":"go test ./..."}`})
	tr.requestTool(provider.ToolCall{ID: "r", Name: "read", ArgumentsJSON: `{"path":"auth/login.go"}`})
	tr.toolOutput(tool.OutputDelta{CallID: "s", Stream: "stdout", Text: strings.Repeat("line\n", 40) + "recent result"})
	view := ansi.Strip(strings.Join(tr.lines(80, false), "\n"))
	for _, want := range []string{"go test ./...", "auth/login.go", "recent result", "running"} {
		if !strings.Contains(view, want) {
			t.Fatalf("compact transcript lost %s: %s", want, view)
		}
	}
	if strings.Count(view, "line\n") > 5 {
		t.Fatal("live tool preview floods transcript")
	}
	tr.finishTool("s", "succeeded", `{"stdout":"ok","stderr":"","exit_code":0}`)
	view = ansi.Strip(strings.Join(tr.lines(80, false), "\n"))
	if !strings.Contains(view, "exit 0") || strings.Contains(view, "recent result") {
		t.Fatal("final outcome not reconciled")
	}
}

func TestE204_NarrowComposerAndMenuStayInsideViewport(t *testing.T) {
	m := &terminalModel{width: 24, height: 8}
	typeText(m, "/")
	for _, line := range strings.Split(strings.TrimSuffix(m.View(), "\n"), "\n") {
		if ansi.StringWidth(line) > m.width {
			t.Fatalf("line exceeds terminal width: %q", line)
		}
	}
	if n := len(strings.Split(strings.TrimSuffix(m.View(), "\n"), "\n")); n > m.height {
		t.Fatalf("menu exceeds height: %d", n)
	}
}

func TestE205_SessionPickerUsesWorkspaceAndResumeContract(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	dir := filepath.Join(home, "sessions")
	current, err := sessionstore.Create(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	target, err := sessionstore.Create(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	targetID := target.ID()
	if err := target.Begin("检查\nparser"); err != nil {
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	other, err := sessionstore.Create(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	m := &terminalModel{ctx: context.Background(), cfg: config{home: home, cwd: root, mode: tool.ModeReadOnly, model: "test"}, p: &scripted.Provider{}, session: current, width: 80, height: 24}
	awaitLocalIO(t, m, m.command("/resume"))
	if m.picker == nil || len(m.picker.sessions) != 2 {
		t.Fatal("session picker did not filter workspace")
	}
	if !strings.Contains(m.View(), "检查 parser") {
		t.Fatal("session picker should preview the first prompt on one line")
	}
	for i, s := range m.picker.sessions {
		if s.ID == targetID {
			m.picker.selected = i
		}
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	awaitLocalIO(t, m, cmd)
	defer m.session.Close()
	if m.session.ID() != targetID || m.picker != nil {
		t.Fatal("picker did not resume selected session")
	}
}

func TestE206_ApprovalNarrowViewPreservesExactArguments(t *testing.T) {
	m := &terminalModel{width: 25, height: 12}
	m.approval = &approvalRequest{Call: provider.ToolCall{Name: "shell", ArgumentsJSON: `{"command":"go test ./..."}`}}
	for _, line := range strings.Split(strings.TrimSuffix(m.View(), "\n"), "\n") {
		if ansi.StringWidth(line) > m.width {
			t.Fatalf("approval exceeds viewport: %q", line)
		}
	}
	if !strings.Contains(strings.Join(m.approvalLines(), ""), "go test ./...") || !strings.Contains(strings.Join(m.approvalLines(), ""), "Original arguments") {
		t.Fatal("approval lost exact action")
	}
}

func TestE207_DraftDuringRunAndStableScrolledView(t *testing.T) {
	m := &terminalModel{width: 80, height: 24, started: time.Now(), historyIndex: 0}
	run := &runHandle{}
	m.run = run
	for i := 0; i < 30; i++ {
		m.appendLog("older activity")
	}
	m.scroll = 10
	before := m.conversationLayout().start
	m.Update(nextEvent{run: run, event: clientEvent{agent: agent.AgentEvent{Type: agent.TextDelta, Text: "new answer"}}})
	m.Update(spinnerTick{run: run})
	if m.conversationLayout().start != before {
		t.Fatal("new activity moved scrolled viewport")
	}
	typeText(m, "next prompt")
	key(m, tea.KeyEnter)
	if string(m.input) != "next prompt" || m.run != run || m.io != nil {
		t.Fatal("draft was submitted or lost during active run")
	}
	if !strings.Contains(ansi.Strip(m.View()), "next prompt") {
		t.Fatal("active run hid composer")
	}
	m.run = nil
	if string(m.input) != "next prompt" {
		t.Fatal("draft lost after completion")
	}
}

func TestE208_RenderedUXExamples(t *testing.T) {
	m := &terminalModel{width: 80, height: 24, cfg: config{model: "deepseek-flash", mode: tool.ModeDefault, contextBytes: agent.DefaultContextBytes}}
	m.appendEntry(entryUser, "Fix login validation")
	m.transcript.requestTool(provider.ToolCall{ID: "r", Name: "read", ArgumentsJSON: `{"path":"auth/login.go"}`})
	m.transcript.finishTool("r", "succeeded", "func validate() { ... }")
	m.transcript.requestTool(provider.ToolCall{ID: "s", Name: "shell", ArgumentsJSON: `{"command":"go test ./..."}`})
	m.transcript.finishTool("s", "succeeded", `{"stdout":"ok auth","stderr":"","exit_code":0}`)
	m.appendEntry(entryAnswer, "Validation fixed. Tests passed.")
	typeText(m, "/re")
	for _, size := range [][2]int{{80, 24}, {40, 12}, {24, 8}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		view := m.View()
		lines := strings.Split(strings.TrimSuffix(view, "\n"), "\n")
		if len(lines) > size[1] {
			t.Fatalf("view has %d rows at height %d", len(lines), size[1])
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > size[0] {
				t.Fatalf("view exceeds width %d: %q", size[0], line)
			}
		}
		t.Logf("Rendered model view %dx%d:\n%s", size[0], size[1], ansi.Strip(view))
	}
}

func TestApprovalPopupKeepsConversationAndComposer(t *testing.T) {
	m := &terminalModel{width: 80, height: 24}
	m.appendLog("Conversation remains visible")
	m.input, m.cursor = []rune("draft"), 5
	m.approval = &approvalRequest{Call: provider.ToolCall{Name: "shell", ArgumentsJSON: `{"command":"go test ./..."}`}}
	view := ansi.Strip(m.View())
	for _, want := range []string{"GoCode", "Conversation remains visible", "Approval required", "go test ./...", "draft"} {
		if !strings.Contains(view, want) {
			t.Fatalf("popup lost %q: %s", want, view)
		}
	}
	if strings.Index(view, "Approval required") > strings.Index(view, "draft") {
		t.Fatal("approval must appear above composer")
	}
	for _, size := range [][2]int{{80, 24}, {40, 12}, {24, 8}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(strings.TrimSuffix(m.View(), "\n"), "\n")
		if len(lines) > size[1] {
			t.Fatalf("approval exceeds height: %d > %d", len(lines), size[1])
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > size[0] {
				t.Fatalf("approval exceeds width: %q", line)
			}
		}
	}
}

func TestLargeCombiningPasteLayout(t *testing.T) {
	input := "界" + strings.Repeat("\u0301", 32768)
	lines, points := composerLayout([]rune(input), 80)
	if len(lines) != 1 || lines[0] != input || points[len(points)-1] != (cursorPoint{0, 2}) {
		t.Fatal("combining marks must stay on the same row and preserve cursor width")
	}
}

func TestComposerCursorAfterCombiningMark(t *testing.T) {
	m := &terminalModel{width: 80, input: []rune("\t界e\u0301!"), cursor: 4}
	if got := m.composerLines(1)[0]; got != "›     界e\u0301▌!" {
		t.Fatalf("cursor split accented character: %q", got)
	}
}

func TestComposerWrapKeepsJoinedEmojiTogether(t *testing.T) {
	lines, _ := composerLayout([]rune("abc👩‍💻x"), 4)
	if strings.Join(lines, "\n") != "abc\n👩‍💻x" {
		t.Fatalf("split emoji across lines: %q", lines)
	}
}

func TestJumpToLatestPreservesDraft(t *testing.T) {
	m := &terminalModel{scroll: 20, input: []rune("draft"), cursor: 2}
	key(m, tea.KeyCtrlEnd)
	if m.scroll != 0 || string(m.input) != "draft" || m.cursor != 2 {
		t.Fatal("jump to latest must reattach the transcript without editing the draft")
	}
}

func TestDraftUndoRedoAndHistoryBoundary(t *testing.T) {
	m := &terminalModel{}
	typeText(m, "界面")
	key(m, tea.KeyLeft)
	typeText(m, "edited\n")
	key(m, tea.KeyCtrlZ)
	if string(m.input) != "界面" || m.cursor != 1 {
		t.Fatal("undo lost original draft or cursor")
	}
	key(m, tea.KeyCtrlY)
	if string(m.input) != "界edited\n面" {
		t.Fatal("redo lost multiline insertion")
	}
	key(m, tea.KeyCtrlZ)
	typeText(m, "x")
	key(m, tea.KeyCtrlY)
	m.Update(tea.KeyMsg{Type: tea.KeyDown, Alt: true})
	if string(m.input) != "界x面" {
		t.Fatal("stale redo or empty history replaced current draft")
	}
}

func TestMainViewFitsTerminalRows(t *testing.T) {
	m := &terminalModel{width: 64, height: 15}
	if rows := strings.Count(m.View(), "\n") + 1; rows != m.height {
		t.Fatalf("rendered %d rows in a %d-row terminal", rows, m.height)
	}
}

func TestApprovalRequiresExplicitChoiceBeforeEnter(t *testing.T) {
	for _, choice := range []tea.KeyType{tea.KeyLeft, tea.KeyRight} {
		r := &approvalRequest{ctx: context.Background(), reply: make(chan bool, 1)}
		m := &terminalModel{approval: r, width: 80, height: 24}
		key(m, tea.KeyEnter)
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y"), Paste: true})
		key(m, choice)
		if m.approval == nil {
			t.Fatal("approval resolved before confirmation")
		}
		key(m, tea.KeyEnter)
		select {
		case allow := <-r.reply:
			if allow != (choice == tea.KeyLeft) {
				t.Fatal("wrong approval decision")
			}
		default:
			t.Fatal("confirmation missing")
		}
	}
}

func TestWorkspaceMentionDrillDown(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "internal"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "internal", "composer.go"), []byte("contents stay local"), 0600); err != nil {
		t.Fatal(err)
	}
	m := &terminalModel{ctx: context.Background(), cfg: config{cwd: root}}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Read @int")})
	if cmd == nil {
		t.Fatal("missing directory lookup")
	}
	m.Update(cmd())
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if cmd == nil {
		t.Fatal("missing nested directory lookup")
	}
	m.Update(cmd())
	typeText(m, "cps")
	key(m, tea.KeyTab)
	if string(m.input) != "Read @internal/composer.go " {
		t.Fatalf("draft %q", m.input)
	}
	key(m, tea.KeyCtrlZ)
	if string(m.input) != "Read @internal/cps" {
		t.Fatal("undo lost original mention query")
	}
}

func TestMentionPathsWithSpacesAndAtSigns(t *testing.T) {
	m := &terminalModel{mentions: mentionState{dir: ".", paths: []string{"team @work/"}}}
	first := m.mentionSuggestions("检查 @team")
	if len(first) != 1 || first[0].text != "检查 @\"team @work/" {
		t.Fatalf("directory: %#v", first)
	}
	m.mentions = mentionState{dir: "team @work", paths: []string{"team @work/a@b.go"}}
	nested := m.mentionSuggestions(first[0].text + "a@b")
	if len(nested) != 1 || nested[0].text != "检查 @\"team @work/a@b.go\" " {
		t.Fatalf("file: %#v", nested)
	}
	prefix, dir, query := mentionToken(nested[0].text + "@next")
	if prefix != nested[0].text || dir != "." || query != "next" {
		t.Fatal("subsequent mention lost")
	}
}

func BenchmarkMentionRedraw(b *testing.B) {
	benchmarkMention(b, false)
}

func BenchmarkMentionQueryChange(b *testing.B) {
	benchmarkMention(b, true)
}

func BenchmarkMentionLongDraftRedraw(b *testing.B) {
	m := &terminalModel{mentions: mentionState{dir: ".", paths: []string{"target.go"}}}
	query := strings.Repeat("context ", 7500) + "@target"
	if len(m.mentionSuggestions(query)) != 1 {
		b.Fatal("missing target")
	}
	query = strings.Clone(query) // The composer reconstructs text from its rune buffer.
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(m.mentionSuggestions(query)) != 1 {
			b.Fatal("lost cached suggestion")
		}
	}
}

func benchmarkMention(b *testing.B, changeQuery bool) {
	m := &terminalModel{mentions: mentionState{dir: "."}}
	for i := 0; i < 1500; i++ {
		m.mentions.paths = append(m.mentions.paths, "module-"+strconv.Itoa(i)+".go")
	}
	m.mentions.paths = append(m.mentions.paths, "target.go")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		query := "review @target"
		if changeQuery && i%2 == 0 {
			query = "review @targe"
		}
		if len(m.mentionSuggestions(query)) != 1 {
			b.Fatal("missing target")
		}
	}
}

func TestMentionResultInvalidatesEmptyMenu(t *testing.T) {
	m := &terminalModel{mentions: mentionState{dir: ".", seq: 2}}
	if len(m.mentionSuggestions("@a")) != 0 {
		t.Fatal("unexpected initial match")
	}
	m.Update(mentionResult{seq: 1, paths: []string{"abandoned"}})
	if len(m.mentionSuggestions("@a")) != 0 {
		t.Fatal("stale lookup became visible")
	}
	m.Update(mentionResult{seq: 2, paths: []string{"active"}})
	items := m.mentionSuggestions("@a")
	if len(items) != 1 || items[0].label != "active" {
		t.Fatal("new result hidden by cached menu")
	}
}

func TestPromptHistorySearch(t *testing.T) {
	m := &terminalModel{inputHistory: []string{"first 界", "other", "last 界"}, input: []rune("draft"), cursor: 2}
	key(m, tea.KeyCtrlR)
	typeText(m, "界")
	if m.historySearch.index != 2 {
		t.Fatal("missing newest match")
	}
	key(m, tea.KeyCtrlR)
	if m.historySearch.index != 0 {
		t.Fatal("missing earlier match")
	}
	key(m, tea.KeyEsc)
	if string(m.input) != "draft" || m.cursor != 2 {
		t.Fatal("cancel changed draft")
	}
	key(m, tea.KeyCtrlR)
	typeText(m, "LAST")
	key(m, tea.KeyEnter)
	if string(m.input) != "last 界" || m.run != nil {
		t.Fatal("selection must populate draft")
	}
	key(m, tea.KeyCtrlZ)
	if string(m.input) != "draft" {
		t.Fatal("undo lost previous draft")
	}
}

func TestFindTranscriptPreservesDraftAndJumps(t *testing.T) {
	m := &terminalModel{width: 60, height: 12, input: []rune("draft"), cursor: 2}
	m.appendLog("first marker\n" + strings.Repeat("middle\n", 30) + "last MARKER")
	key(m, tea.KeyCtrlF)
	typeText(m, "marker")
	if !strings.Contains(m.View(), "last MARKER") {
		t.Fatal("missing latest match")
	}
	key(m, tea.KeyCtrlF)
	key(m, tea.KeyEnter)
	if m.scroll == 0 || !strings.Contains(m.View(), "first marker") || string(m.input) != "draft" || m.cursor != 2 {
		t.Fatal("jump lost match or draft")
	}
}

func TestReplacementPreviewCountsChangedHunk(t *testing.T) {
	lines := strings.Join(replacementPreview("main.go", "same\nold\nend\n", "same\nnew\nextra\nend\n", 80), "\n")
	if ansi.Strip(lines) != "Replacement hunk +2 −1 · main.go\n- old\n+ new\n+ extra" {
		t.Fatalf("unexpected preview: %s", lines)
	}
	lines = strings.Join(replacementPreview("file", "last", "last\n", 80), "\n")
	if !strings.Contains(lines, "fragment ends without newline") {
		t.Fatal("newline-only edit hidden")
	}
}

func TestBudgetWarningAndReportedUsage(t *testing.T) {
	m := &terminalModel{width: 42, height: 15, cfg: config{model: strings.Repeat("model", 20), contextBytes: 100}, contextBytes: 85}
	if !strings.Contains(ansi.Strip(m.View()), "85% byte budget") {
		t.Fatal("model displaced budget warning")
	}
	if m.tokenStatus() != "unavailable" {
		t.Fatal("missing usage presented as known")
	}
	m.usage = provider.Usage{Known: true, InputTokens: 0, OutputTokens: 7}
	if m.tokenStatus() != "0 input / 7 output tokens" {
		t.Fatal("reported token counts lost")
	}
}

func TestBracketedPasteLineEndingsAndSizeFeedback(t *testing.T) {
	m := &terminalModel{width: 80, height: 24}
	paste := func(s string) { m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s), Paste: true}) }
	paste("a\r\nb\rc")
	if string(m.input) != "a\nb\nc" {
		t.Fatalf("paste changed lines: %q", m.input)
	}
	key(m, tea.KeyCtrlZ)
	if len(m.input) != 0 {
		t.Fatal("paste must undo in one edit")
	}
	paste(strings.Repeat("a", maxInputBytes-3) + "界")
	paste("x")
	if len(string(m.input)) != maxInputBytes || !strings.Contains(m.View(), "64 KiB") {
		t.Fatal("overflow must preserve draft and explain the limit")
	}
	key(m, tea.KeyBackspace)
	if m.draftNotice != "" {
		t.Fatal("stale limit warning after deletion")
	}
}

func TestExternalEditorDraftResult(t *testing.T) {
	m := &terminalModel{ctx: context.Background(), input: []rune("draft"), cursor: 2}
	t.Setenv("VISUAL", filepath.Join(t.TempDir(), "missing-editor"))
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlG})
	m.Update(cmd())
	if string(m.input) != "draft" || m.cursor != 2 || !strings.Contains(m.draftNotice, "Editor") {
		t.Fatal("failed launch damaged draft or hid error")
	}
	m.Update(editedDraft{text: "edited\n界"})
	key(m, tea.KeyCtrlZ)
	if string(m.input) != "draft" || m.cursor != 2 {
		t.Fatal("editor result must undo as one edit")
	}
}

func TestScrollbackExportExcludesDraftAndControls(t *testing.T) {
	m := &terminalModel{width: 80, input: []rune("unsent draft")}
	m.appendLog("captured result\x1b[31m")
	var out strings.Builder
	if err := m.printScrollback(&out); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "captured result") || strings.ContainsAny(s, "\x1b") || strings.Contains(s, "unsent draft") {
		t.Fatalf("unexpected scrollback %q", s)
	}
}

func TestSessionApprovalMatchesOnlyReviewedNativeAction(t *testing.T) {
	call := provider.ToolCall{ID: "one", Name: "edit", ArgumentsJSON: `{"path":"a","old_text":"old","new_text":"x"}`}
	r := &approvalRequest{ctx: context.Background(), reply: make(chan bool, 1), Call: call}
	m := &terminalModel{approval: r, width: 100, height: 32}
	typeText(m, "s")
	if len(m.sessionGrants) != 0 {
		t.Fatal("grant before confirmation")
	}
	key(m, tea.KeyEnter)
	id, _ := grantIdentity(call)
	if !m.sessionGrants[id] {
		t.Fatal("missing grant")
	}
	call.ID = "two"
	second := &approvalRequest{ctx: context.Background(), reply: make(chan bool, 1), Call: call}
	m.run = &runHandle{}
	m.Update(nextEvent{run: m.run, event: clientEvent{approval: second}})
	select {
	case ok := <-second.reply:
		if !ok {
			t.Fatal("grant denied")
		}
	default:
		t.Fatal("identical action not approved")
	}
	call.ArgumentsJSON = `{"path":"a","old_text":"old","new_text":"y"}`
	changed, _ := grantIdentity(call)
	if m.sessionGrants[changed] {
		t.Fatal("changed payload matched")
	}
	call.Name = "shell"
	if _, ok := grantIdentity(call); ok {
		t.Fatal("shell eligible for session grant")
	}
}

func TestWholeFileWriteNeverUsesSessionGrant(t *testing.T) {
	call := provider.ToolCall{ID: "write-1", Name: "write", ArgumentsJSON: `{"path":"main.go","content":"agent version"}`}
	if _, ok := grantIdentity(call); ok {
		t.Fatal("whole-file write is eligible for reusable approval")
	}
	// Simulate a stale grant left by the old implementation. Even a matching
	// hash must not bypass review of the next write.
	oldIdentity := sha256.Sum256([]byte(call.Name + "\x00" + call.ArgumentsJSON))
	r := &approvalRequest{ctx: context.Background(), reply: make(chan bool, 1), Call: call}
	m := &terminalModel{width: 100, height: 32, run: &runHandle{}, sessionGrants: map[[32]byte]bool{oldIdentity: true}}
	m.Update(nextEvent{run: m.run, event: clientEvent{approval: r}})
	if m.approval != r || strings.Contains(ansi.Strip(m.View()), "4 Repeat") {
		t.Fatal("write did not require fresh approval")
	}
	typeText(m, "4")
	key(m, tea.KeyEnter)
	select {
	case <-r.reply:
		t.Fatal("ineligible repeat shortcut approved a write")
	default:
	}
	// The user rejects the new write, for example after editing main.go.
	typeText(m, "2")
	key(m, tea.KeyEnter)
	select {
	case allowed := <-r.reply:
		if allowed {
			t.Fatal("write was approved despite denial")
		}
	default:
		t.Fatal("denial not delivered")
	}
}

func TestRenameSessionVisibleInPicker(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	s, err := sessionstore.Create(filepath.Join(home, "sessions"), root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := &terminalModel{ctx: context.Background(), session: s, cfg: config{home: home, cwd: root}, width: 80, height: 24}
	for _, name := range []string{"first", "解析器 review"} {
		awaitLocalIO(t, m, m.command("/rename "+name))
	}
	awaitLocalIO(t, m, m.command("/resume"))
	if !strings.Contains(m.View(), "解析器 review") {
		t.Fatal("picker lost updated name")
	}
}

func TestClippedMenuReportsPosition(t *testing.T) {
	m := &terminalModel{width: 42, height: 10}
	typeText(m, "/")
	key(m, tea.KeyUp)
	n := strconv.Itoa(len(slashCommands))
	if !strings.Contains(ansi.Strip(m.View()), n+"/"+n+" ·") {
		t.Fatal("clipped menu must expose wrapped selection position")
	}
}

func TestLiveActivityIdentifiesCommandWhileScrolled(t *testing.T) {
	run := &runHandle{}
	m := &terminalModel{run: run, width: 60, height: 16, started: time.Now(), scroll: 1}
	m.transcript.requestTool(provider.ToolCall{ID: "sh", Name: "shell", ArgumentsJSON: `{"command":"go test ./..."}`})
	m.Update(nextEvent{run: run, event: clientEvent{agent: agent.AgentEvent{Type: agent.ToolOutputDelta, Output: tool.OutputDelta{CallID: "sh", Stream: "stderr", Text: "diagnostic"}}}})
	if m.activity != "Run · stderr · go test ./..." || m.scroll != 1 {
		t.Fatalf("unexpected activity or scroll: %q %d", m.activity, m.scroll)
	}
}

func TestRunningDraftCanCompleteMentionWithoutSubmitting(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("private text"), 0600); err != nil {
		t.Fatal(err)
	}
	run := &runHandle{}
	m := &terminalModel{ctx: context.Background(), cfg: config{cwd: root}, run: run, width: 80, height: 24}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("next @no")})
	if cmd == nil {
		t.Fatal("missing directory lookup during run")
	}
	m.Update(cmd())
	key(m, tea.KeyEnter)
	if string(m.input) != "next @no" || m.run != run {
		t.Fatal("Enter must leave the draft and active run alone")
	}
	key(m, tea.KeyTab)
	if string(m.input) != "next @notes.txt " || m.run != run {
		t.Fatal("Tab must complete the draft only")
	}
}

func TestToggleDetailsKeepsDetachedReadingPosition(t *testing.T) {
	m := &terminalModel{width: 60, height: 12}
	m.transcript.requestTool(provider.ToolCall{ID: "r", Name: "read", ArgumentsJSON: `{"path":"file"}`})
	m.transcript.finishTool("r", "succeeded", strings.Repeat("older tool output\n", 30))
	m.appendLog("reading marker")
	m.appendLog(strings.Repeat("later row\n", 25))
	for i, line := range m.conversationLayout().lines {
		if strings.Contains(line, "reading marker") {
			m.scroll = i + 1
			break
		}
	}
	for _, toggle := range []func(){func() { key(m, tea.KeyCtrlO) }, func() { m.command("/details") }} {
		toggle()
		layout := m.conversationLayout()
		if m.scroll == 0 || !strings.Contains(layout.lines[layout.start], "reading marker") {
			t.Fatal("details toggle displaced reading position")
		}
	}
}

func TestResizeKeepsVisibleMessageAfterEarlierTextRewraps(t *testing.T) {
	m := &terminalModel{width: 80, height: 12}
	m.appendLog(strings.Repeat("wide ", 150))
	m.appendLog("reading here")
	m.appendLog(strings.Repeat("later\n", 30))
	for i, line := range m.conversationLayout().lines {
		if strings.Contains(line, "reading here") {
			m.scroll = i + 1
			break
		}
	}
	for _, width := range []int{27, 80} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 12})
		layout := m.conversationLayout()
		if !strings.Contains(layout.lines[layout.start], "reading here") {
			t.Fatal("reflow displaced the visible message")
		}
	}
}

func TestApprovalNumberedChoicesAndReviewGate(t *testing.T) {
	for _, tc := range []struct {
		key   string
		allow bool
	}{{"1", true}, {"2", false}} {
		r := &approvalRequest{ctx: context.Background(), reply: make(chan bool, 1), Call: provider.ToolCall{Name: "shell", ArgumentsJSON: `{"command":"go test ./..."}`}}
		m := &terminalModel{approval: r, width: 80, height: 24}
		key(m, tea.KeyEnter)
		if m.approval == nil {
			t.Fatal("unselected Enter approved")
		}
		typeText(m, tc.key)
		if !strings.Contains(ansi.Strip(m.View()), map[string]string{"1": "[1 Allow once]", "2": "[2 Deny]"}[tc.key]) {
			t.Fatal("selected decision lacks a visible focus indicator")
		}
		if m.approval == nil {
			t.Fatal("number selected without confirmation")
		}
		key(m, tea.KeyEnter)
		select {
		case allow := <-r.reply:
			if allow != tc.allow {
				t.Fatal("wrong numbered decision")
			}
		default:
			t.Fatal("decision not submitted")
		}
	}
	r := &approvalRequest{ctx: context.Background(), reply: make(chan bool, 1), Call: provider.ToolCall{Name: "shell", ArgumentsJSON: `{"command":"` + strings.Repeat("long command ", 80) + `"}`}}
	m := &terminalModel{approval: r, width: 24, height: 8}
	typeText(m, "1")
	key(m, tea.KeyEnter)
	if m.approval == nil {
		t.Fatal("allowed before last review page")
	}
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "Review") || !strings.Contains(view, "2 Deny") {
		t.Fatalf("review gate is unclear: %s", view)
	}
	for m.approvalPage < m.approvalPages()-1 {
		key(m, tea.KeyPgDown)
	}
	typeText(m, "1")
	key(m, tea.KeyEnter)
	select {
	case allow := <-r.reply:
		if !allow {
			t.Fatal("reviewed action denied")
		}
	default:
		t.Fatal("reviewed action not confirmed")
	}
}

func TestApprovalFeedbackAndResponsiveChoices(t *testing.T) {
	r := &approvalRequest{ctx: context.Background(), reply: make(chan bool, 1), Call: provider.ToolCall{Name: "edit", ArgumentsJSON: `{"path":"main.go","old_text":"old","new_text":"new"}`}}
	m := &terminalModel{approval: r, width: 80, height: 24}
	view := ansi.Strip(m.View())
	for _, want := range []string{"Approval required", "Edit", "1 Allow once", "2 Deny", "3 Deny with feedback", "4 Repeat exact action"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q: %s", want, view)
		}
	}
	typeText(m, "3")
	typeText(m, strings.Repeat("keep user changes ", 10))
	m.Update(tea.WindowSizeMsg{Width: 24, Height: 8})
	lines := strings.Split(m.View(), "\n")
	if len(lines) > 8 || !strings.Contains(ansi.Strip(m.View()), "▌") {
		t.Fatalf("feedback cursor or layout lost: %q", lines)
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > 24 {
			t.Fatalf("approval line exceeds width: %q", line)
		}
	}
	key(m, tea.KeyEnter)
	select {
	case allow := <-r.reply:
		if allow || !strings.Contains(r.reason, "keep user changes") {
			t.Fatal("feedback did not deny with reason")
		}
	default:
		t.Fatal("feedback decision missing")
	}
}

func TestApprovalFrameUsesTerminalCellsAndKeepsDraft(t *testing.T) {
	for _, size := range [][2]int{{100, 32}, {80, 24}, {42, 15}, {24, 13}, {24, 8}} {
		m := &terminalModel{width: size[0], height: size[1], input: []rune("next draft"), cursor: 10}
		m.appendLog("Earlier conversation")
		m.approval = &approvalRequest{ctx: context.Background(), reply: make(chan bool, 1), Call: provider.ToolCall{Name: "shell", ArgumentsJSON: `{"command":"echo 你好世界 && go test ./..."}`}}
		for page := 0; page < m.approvalPages(); page++ {
			m.approvalPage = page
			lines := m.approvalPopup()
			if m.approvalFramed() {
				if !strings.HasPrefix(ansi.Strip(lines[0]), "╭") || !strings.HasPrefix(ansi.Strip(lines[len(lines)-1]), "╰") {
					t.Fatalf("missing real border: %q", lines)
				}
				for _, line := range lines {
					if ansi.StringWidth(line) != size[0] {
						t.Fatalf("misaligned frame at %v: %q", size, line)
					}
				}
			}
			view := ansi.Strip(m.View())
			if !strings.Contains(view, "next draft") || len(strings.Split(view, "\n")) > size[1] {
				t.Fatalf("approval hid composer or overflowed viewport %v: %q", size, view)
			}
		}
	}
}

func TestApprovalFrameShowsExactPayloadAndChoiceFocus(t *testing.T) {
	r := &approvalRequest{ctx: context.Background(), reply: make(chan bool, 1), Call: provider.ToolCall{Name: "shell", ArgumentsJSON: `{"command":"go test ./..."}`}}
	m := &terminalModel{width: 90, height: 28, approval: r}
	typeText(m, "1")
	view := ansi.Strip(strings.Join(m.approvalPopup(), "\n"))
	for _, want := range []string{"╭", "╰", "├", "Approval required", "Run command: go test ./...", "Original arguments:", r.Call.ArgumentsJSON, "[1 Allow once]", "2 Deny"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q: %s", want, view)
		}
	}
	key(m, tea.KeyEnter)
	select {
	case allowed := <-r.reply:
		if !allowed {
			t.Fatal("selected action denied")
		}
	default:
		t.Fatal("selection not confirmed")
	}
}

func TestApprovalResizeRequiresFreshReview(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   string
		choice string
	}{
		{"shell", `{"command":"` + strings.Repeat("echo x && ", 120) + `true"}`, "1"},
		{"edit", `{"path":"a.txt","old_text":"old","new_text":"` + strings.Repeat("replacement ", 120) + `"}`, "4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &approvalRequest{ctx: context.Background(), reply: make(chan bool, 1), Call: provider.ToolCall{Name: tc.name, ArgumentsJSON: tc.args}}
			m := &terminalModel{approval: r, width: 24, height: 8}
			for m.approvalPage < m.approvalPages()-1 {
				key(m, tea.KeyPgDown)
			}
			typeText(m, tc.choice)
			if m.approvalChoice == "" || m.approvalPage == 0 {
				t.Fatal("fixture must have a selected decision on a later page")
			}
			page, choice := m.approvalPage, m.approvalChoice
			m.Update(tea.WindowSizeMsg{Width: 24, Height: 8})
			if m.approvalPage != page || m.approvalChoice != choice {
				t.Fatal("unchanged viewport reset review")
			}
			m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
			if m.approvalPage != 0 || m.approvalChoice != "" || m.approvalPages() < 2 {
				t.Fatal("changed pagination must restart review and clear confirmation")
			}
			key(m, tea.KeyEnter)
			select {
			case <-r.reply:
				t.Fatal("resize allowed an unreviewed request")
			default:
			}
			for m.approvalPage < m.approvalPages()-1 {
				key(m, tea.KeyPgDown)
			}
			typeText(m, tc.choice)
			key(m, tea.KeyEnter)
			select {
			case allowed := <-r.reply:
				if !allowed {
					t.Fatal("reviewed request denied")
				}
			default:
				t.Fatal("reviewed request not confirmed")
			}
		})
	}
}

func TestSessionGrantRejectsChangedGuidanceOrTarget(t *testing.T) {
	call := provider.ToolCall{ID: "one", Name: "edit", ArgumentsJSON: `{"path":"a","old_text":"old","new_text":"x"}`}
	old := &approvalRequest{Call: call, guidance: "guidance-v1:target-v1"}
	id, ok := old.grantIdentity()
	if !ok {
		t.Fatal("edit not eligible for reviewed action")
	}
	m := &terminalModel{run: &runHandle{}, sessionGrants: map[[32]byte]bool{id: true}}
	for _, version := range []string{"guidance-v2:target-v1", "guidance-v1:target-v2"} {
		next := &approvalRequest{Call: call, guidance: version, ctx: context.Background(), reply: make(chan bool, 1)}
		m.applyClientEvent(clientEvent{approval: next})
		if m.approval != next {
			t.Fatal("changed version reused cached approval")
		}
		select {
		case <-next.reply:
			t.Fatal("changed version was auto-approved")
		default:
		}
	}
}

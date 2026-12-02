package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/mattn/go-runewidth"
)

const maxInputBytes = 64 << 10
const maxDisplayRunes = 128 << 10

type terminalModel struct {
	ctx          context.Context
	cfg          config
	p            provider.Provider
	session      *session
	run          *runHandle
	approval     *approvalRequest
	input        []rune
	cursor       int
	inputHistory []string
	historyIndex int
	transcript   transcript
	pendingText  strings.Builder
	verbose      bool
	activity     string
	started      time.Time
	frame        int
	blink        bool
	width        int
	height       int
	scroll       int // One-based top row while scrolled back. Zero follows the latest output.
	approvalPage int
	contextBytes int
	usage        provider.Usage
	quitting     bool
	cancelling   bool
	err          error
	io           *localIO
	preview      approvalPreview
}

type nextEvent struct {
	run   *runHandle
	event clientEvent
	done  bool
}

func receiveEvent(run *runHandle) tea.Cmd {
	return func() tea.Msg {
		event, ok := <-run.events
		return nextEvent{run: run, event: event, done: !ok}
	}
}

func runInteractive(ctx context.Context, cfg config, p provider.Provider, s *session, out io.Writer) (runErr error) {
	info, err := os.Stdin.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return errors.New("interactive mode requires a terminal; provide a prompt for one-shot mode")
	}
	m := &terminalModel{ctx: ctx, cfg: cfg, p: p, session: s, width: 80, height: 24, verbose: cfg.thinking}
	m.restoreView()
	m.contextBytes = measureSessionContext(cfg, p, s)
	defer func() {
		if m.session != s {
			runErr = errors.Join(runErr, m.session.Close())
		}
	}()
	defer func() {
		if m.io != nil {
			m.io.cancel()
			<-m.io.done
			result := m.io.result
			if result.session != nil {
				m.session = result.session
			}
			if result.run != nil {
				m.run = result.run
			}
			if m.io.kind == ioSave {
				m.run = nil
			}
			runErr = errors.Join(runErr, result.err)
		}
		if m.run != nil {
			m.run.Cancel()
			m.run.Wait()
			runErr = errors.Join(runErr, m.session.abort())
		}
	}()
	_, err = tea.NewProgram(m, tea.WithContext(ctx), tea.WithoutSignalHandler(), tea.WithInput(os.Stdin), tea.WithOutput(out), tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	return errors.Join(err, m.err)
}

type blinkTick struct{}

func nextBlink(delay time.Duration) tea.Cmd {
	return tea.Tick(delay, func(time.Time) tea.Msg { return blinkTick{} })
}

func (m *terminalModel) Init() tea.Cmd { return nextBlink(900 * time.Millisecond) }

func (m *terminalModel) appendLog(text string) {
	m.transcript.add(entryInfo, text)
}

func (m *terminalModel) appendEntry(kind entryKind, text string) {
	m.transcript.add(kind, text)
}

func (m *terminalModel) flushText() {
	m.appendEntry(entryAnswer, m.pendingText.String())
	m.pendingText.Reset()
}

type spinnerTick struct{ run *runHandle }

func tickSpinner(run *runHandle) tea.Cmd {
	return tea.Tick(90*time.Millisecond, func(time.Time) tea.Msg { return spinnerTick{run: run} })
}

func (m *terminalModel) restoreView() {
	m.transcript = transcript{}
	m.scroll = 0
	m.inputHistory = nil
	m.contextBytes = -1
	m.usage = m.session.usage
	m.appendLog("Session " + m.session.id + "\n")
	m.appendLog("Local session history includes prompts, reasoning and tool results. Do not enter secrets.\n")
	if string(m.cfg.mode) == "full-access" {
		m.appendLog("Warning: full-access permits unsandboxed shell commands and file changes.\n")
	}
	for _, msg := range m.session.history {
		switch msg.Role {
		case provider.RoleUser:
			text := msg.Content[0].Text
			m.inputHistory = append(m.inputHistory, text)
			m.appendEntry(entryUser, text)
		case provider.RoleAssistant:
			for _, b := range msg.Content {
				if b.Kind == provider.ContentText {
					m.appendEntry(entryAnswer, b.Text)
				} else if b.Kind == provider.ContentReasoning {
					m.appendEntry(entryReasoning, b.Text)
				} else if b.Kind == provider.ContentToolCall {
					m.transcript.requestTool(b.Call)
				}
			}
		case provider.RoleTool:
			result := msg.Content[0].Result
			status := "succeeded"
			if result.IsError {
				status = "error"
			}
			m.transcript.finishTool(result.CallID, status, result.Content)
		}
	}
	m.historyIndex = len(m.inputHistory)
	if m.session.interrupted {
		m.appendLog("\nPrevious run interrupted; inspect workspace changes. No tools replayed.\n")
	}
}

func (m *terminalModel) submit() tea.Cmd {
	prompt := strings.TrimSpace(string(m.input))
	if prompt == "" {
		return nil
	}
	m.input, m.cursor = nil, 0
	if strings.HasPrefix(prompt, "/") {
		return m.command(prompt)
	}
	m.inputHistory = append(m.inputHistory, prompt)
	m.historyIndex = len(m.inputHistory)
	cfg := m.cfg
	cfg.prompt, cfg.history = prompt, m.session.history
	s, provider := m.session, m.p
	m.started, m.frame, m.activity, m.scroll = time.Now(), 0, "Preparing session", 0
	m.cancelling = false
	return m.startIO(ioPrepare, func(ctx context.Context) localIOResult {
		instructions, err := loadInstructions(cfg.home, cfg.cwd)
		if err != nil {
			return localIOResult{err: err}
		}
		if err := ctx.Err(); err != nil {
			return localIOResult{err: err}
		}
		cfg.instructions = instructions
		if err := s.begin(prompt); err != nil {
			return localIOResult{err: err}
		}
		run, err := startRun(ctx, cfg, provider, true)
		if err != nil {
			return localIOResult{err: errors.Join(err, s.abort())}
		}
		return localIOResult{run: run, prompt: prompt}
	})
}

func (m *terminalModel) command(text string) tea.Cmd {
	command, arg, _ := strings.Cut(text, " ")
	arg = strings.TrimSpace(arg)
	switch command {
	case "/help":
		m.appendLog("\n/help  /new  /resume ID  /model [name]  /status  /thinking  /exit\nUp/Down, PgUp/PgDn or mouse wheel scroll the conversation. Alt+Up/Down recalls prompts.\nEnter submits. Ctrl+J adds a newline. Ctrl+O expands reasoning and tool details.\n")
	case "/new", "/resume":
		if command == "/resume" && arg == m.session.id {
			return nil
		}
		dir, cfg, previous, p := filepath.Join(m.cfg.home, "sessions"), m.cfg, m.session, m.p
		m.activity = "Loading session"
		return m.startIO(ioSwitch, func(ctx context.Context) localIOResult {
			var next *session
			var err error
			if command == "/new" {
				next, err = createSession(dir, cfg.cwd)
			} else {
				next, err = resumeSession(dir, cfg.cwd, arg)
			}
			if err != nil {
				return localIOResult{err: err}
			}
			if err := ctx.Err(); err != nil {
				return localIOResult{err: errors.Join(err, next.Close())}
			}
			if err := previous.Close(); err != nil {
				return localIOResult{err: errors.Join(err, next.Close()), fatal: true}
			}
			return localIOResult{session: next, contextBytes: measureSessionContext(cfg, p, next)}
		})
	case "/model":
		if arg == "" {
			m.appendLog("\nModel: " + m.cfg.model + "\n")
			return nil
		}
		p, err := openai.New(openai.Config{Dialect: m.cfg.dialect, Model: arg, APIKey: m.cfg.key, Thinking: m.cfg.thinking})
		if err != nil {
			m.appendLog("\n" + err.Error() + "\n")
			return nil
		}
		m.cfg.model, m.p = arg, p
		m.appendLog("\nModel: " + arg + "\n")
	case "/thinking":
		if arg == "" {
			m.appendLog(fmt.Sprintf("DeepSeek thinking: %t (use /thinking on or off)", m.cfg.thinking))
			return nil
		}
		if arg != "on" && arg != "off" {
			m.appendLog("Usage: /thinking on|off")
			return nil
		}
		p, err := openai.New(openai.Config{Dialect: m.cfg.dialect, Model: m.cfg.model, APIKey: m.cfg.key, Thinking: arg == "on"})
		if err != nil {
			m.appendLog(err.Error())
			return nil
		}
		m.cfg.thinking, m.p = arg == "on", p
		if m.cfg.thinking {
			m.verbose = true
			m.appendLog("Reasoning is saved locally and returned to DeepSeek. Use /new if older history is incompatible.")
		}
		m.appendLog("Thinking " + arg)
	case "/status":
		m.appendLog(fmt.Sprintf("\nSession: %s\nWorkspace: %s\nModel: %s / %s\nContext: %s\nMode: %s\n", m.session.id, m.cfg.cwd, m.cfg.dialect, m.cfg.model, m.contextStatus(), m.cfg.mode))
	case "/exit":
		return tea.Quit
	default:
		m.appendLog("\nUnknown command. Use /help.\n")
	}
	return nil
}

func (m *terminalModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case localIOFinished:
		if m.io != msg.task {
			return m, nil
		}
		return m, m.finishIO(msg.task)
	case blinkTick:
		m.blink = !m.blink && m.run == nil && m.io == nil
		if m.blink {
			return m, nextBlink(180 * time.Millisecond)
		}
		return m, nextBlink(3 * time.Second)
	case spinnerTick:
		if m.run != nil && msg.run == m.run {
			m.flushText()
			m.frame++
			return m, tickSpinner(m.run)
		}
	case tea.WindowSizeMsg:
		m.width, m.height = max(20, msg.Width), max(8, msg.Height)
		if m.approval != nil {
			m.approvalPage = min(m.approvalPage, m.approvalPages()-1)
		}
	case nextEvent:
		if msg.run != m.run {
			return m, nil
		}
		if msg.done || msg.event.approval != nil || msg.event.agent.Type != agent.TextDelta {
			m.flushText()
		}
		if msg.done {
			run, s, cfg, p := m.run, m.session, m.cfg, m.p
			m.clearApproval()
			m.activity = "Saving session"
			return m, m.startIO(ioSave, func(_ context.Context) localIOResult {
				result := run.Wait()
				err := finishSessionRun(s, result)
				size := result.Conversation.ContextBytes
				if err != nil {
					size = measureSessionContext(cfg, p, s)
				}
				return localIOResult{runResult: result, err: err, contextBytes: size}
			})
		}
		if m.cancelling {
			return m, receiveEvent(m.run)
		}
		if msg.event.approval != nil {
			if msg.event.approval.ctx.Err() != nil {
				return m, receiveEvent(m.run)
			}
			m.approval, m.approvalPage = msg.event.approval, 0
			m.activity = "Awaiting approval"
		} else {
			e := msg.event.agent
			switch e.Type {
			case agent.ModelStarted:
				m.activity = "Waiting for model"
				m.transcript.boundary = true
			case agent.ModelCompleted:
				m.activity = "Model response complete"
				m.transcript.boundary = true
			case agent.ReasoningDelta:
				m.activity = "Thinking"
				m.appendEntry(entryReasoning, e.Text)
			case agent.TextDelta:
				m.activity = "Responding"
				m.pendingText.WriteString(e.Text)
			case agent.ToolRequested:
				m.activity = "Tool requested: " + terminalText(e.Call.Name)
				m.transcript.requestTool(e.Call)
			case agent.ToolOutputDelta:
				m.activity = "Running tool: " + e.Output.Stream
				m.transcript.toolOutput(e.Output)
			case agent.ToolCompleted:
				m.clearApproval()
				m.activity = "Tool " + string(e.Result.Status)
				m.transcript.finishTool(e.Result.CallID, string(e.Result.Status), e.Result.Content)
			case agent.ContextMeasured:
				m.contextBytes = e.ContextBytes
			case agent.ModelUsage:
				m.usage = e.Usage
			}
		}
		return m, receiveEvent(m.run)
	case tea.MouseMsg:
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.scrollBy(-3)
		case tea.MouseButtonWheelDown:
			m.scrollBy(3)
		}
	case tea.KeyMsg:
		key := msg.String()
		switch key {
		case "up":
			m.scrollBy(-1)
			return m, nil
		case "down":
			m.scrollBy(1)
			return m, nil
		case "pgup":
			m.scrollBy(-max(1, m.height/2))
			return m, nil
		case "pgdown":
			m.scrollBy(max(1, m.height/2))
			return m, nil
		}
		if m.io != nil {
			if key == "ctrl+c" || key == "esc" || key == "ctrl+d" {
				m.io.cancel()
				m.cancelling = true
				m.quitting = m.quitting || key == "ctrl+d" || (key == "ctrl+c" && m.io.kind == ioSwitch)
				m.activity = "Finishing local I/O"
			}
			return m, nil
		}
		if key == "ctrl+c" || key == "esc" || key == "ctrl+d" {
			if m.run != nil {
				m.run.Cancel()
				m.clearApproval()
				m.activity = "Cancelling"
				m.cancelling = true
				m.quitting = m.quitting || key == "ctrl+d"
				return m, nil
			}
			if key != "esc" {
				return m, tea.Quit
			}
			return m, nil
		}
		if m.approval != nil {
			switch key {
			case "y", "n":
				// Require the last page of a long request before permitting it.
				if key == "n" || m.approvalPage == m.approvalPages()-1 {
					accepted := m.approval.Respond(key == "y")
					m.clearApproval()
					if accepted {
						m.activity = "Decision submitted"
					} else {
						m.activity = "Approval expired"
					}
				}
			}
			return m, nil
		}
		if key == "ctrl+o" {
			m.verbose = !m.verbose
			m.scroll = 0
			return m, nil
		}
		if m.run != nil {
			return m, nil
		}
		switch msg.Type {
		case tea.KeyEnter:
			if !msg.Alt {
				return m, m.submit()
			}
			m.insert("\n")
		case tea.KeyCtrlJ:
			m.insert("\n")
		case tea.KeyBackspace:
			if m.cursor > 0 {
				m.input = append(m.input[:m.cursor-1], m.input[m.cursor:]...)
				m.cursor--
			}
		case tea.KeyDelete:
			if m.cursor < len(m.input) {
				m.input = append(m.input[:m.cursor], m.input[m.cursor+1:]...)
			}
		case tea.KeyLeft:
			m.cursor = max(0, m.cursor-1)
		case tea.KeyRight:
			m.cursor = min(len(m.input), m.cursor+1)
		case tea.KeyUp, tea.KeyDown:
			if !msg.Alt {
				return m, nil
			}
			if msg.Type == tea.KeyUp {
				m.historyIndex = max(0, m.historyIndex-1)
			} else {
				m.historyIndex = min(len(m.inputHistory), m.historyIndex+1)
			}
			m.input = nil
			if m.historyIndex < len(m.inputHistory) {
				m.input = []rune(m.inputHistory[m.historyIndex])
			}
			m.cursor = len(m.input)
		case tea.KeySpace:
			m.insert(" ")
		case tea.KeyRunes:
			m.insert(string(msg.Runes))
		}
	}
	return m, nil
}

func (m *terminalModel) insert(text string) {
	text = terminalText(text)
	if len(string(m.input))+len(text) > maxInputBytes {
		return
	}
	runes := []rune(text)
	next := make([]rune, 0, len(m.input)+len(runes))
	next = append(next, m.input[:m.cursor]...)
	next = append(next, runes...)
	next = append(next, m.input[m.cursor:]...)
	m.input = next
	m.cursor += len(runes)
}

// Width-limited plain text for input and approval previews.
func wrapLines(text string, width int) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		runes := []rune(strings.ReplaceAll(line, "\t", "    "))
		start, cells := 0, 0
		for i, r := range runes {
			w := runewidth.RuneWidth(r)
			if i > start && cells+w > width {
				lines = append(lines, string(runes[start:i]))
				start, cells = i, 0
			}
			cells += w
		}
		lines = append(lines, string(runes[start:]))
	}
	return lines
}

func (m *terminalModel) approvalLines() []string {
	if m.approval == nil {
		return nil
	}
	width := max(1, m.width-2)
	if m.preview.request == m.approval && m.preview.width == width {
		return m.preview.lines
	}
	call := m.approval.Call
	text := visibleApprovalText(call.Name + "\n" + call.ArgumentsJSON)
	if call.Name == "edit" {
		var args struct {
			Path string `json:"path"`
			Old  string `json:"old_text"`
			New  string `json:"new_text"`
		}
		if json.Unmarshal([]byte(call.ArgumentsJSON), &args) == nil {
			text = "Exact replacement: " + visibleApprovalText(args.Path) + "\n- " +
				strings.ReplaceAll(visibleApprovalText(args.Old), "\n", "\n- ") + "\n+ " +
				strings.ReplaceAll(visibleApprovalText(args.New), "\n", "\n+ ") + "\n\nOriginal arguments:\n" + text
		}
	}
	lines := wrapLines(text, width)
	m.preview = approvalPreview{request: m.approval, width: width, lines: lines}
	return lines
}

// Escape nonprinting characters visibly rather than dropping them from an
// approval preview. The exact original JSON remains the executor's input.
func visibleApprovalText(text string) string {
	var b strings.Builder
	for _, r := range text {
		if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			q := strconv.QuoteRuneToASCII(r)
			b.WriteString(q[1 : len(q)-1])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (m *terminalModel) approvalPages() int {
	n := max(1, m.height-5-max(0, m.mascotHeight()-1))
	return max(1, (len(m.approvalLines())+n-1)/n)
}

func (m *terminalModel) scrollBy(delta int) {
	if m.approval != nil {
		step := 1
		if delta < 0 {
			step = -1
		}
		m.approvalPage = max(0, min(m.approvalPage+step, m.approvalPages()-1))
		return
	}
	lines, rows, start := m.conversation(m.promptLines())
	start = max(0, start+delta)
	m.scroll = 0
	if start < len(lines)-rows {
		m.scroll = start + 1
	}
}

func (m *terminalModel) conversation(inputLines []string) (lines []string, rows, start int) {
	lines = m.transcript.lines(max(1, m.width-2), m.verbose)
	rows = max(1, m.height-max(len(inputLines), m.mascotHeight())-4)
	start = max(0, len(lines)-rows)
	if m.scroll > 0 {
		start = min(start, m.scroll-1)
	}
	return
}

func (m *terminalModel) View() string {
	if m.approval != nil {
		lines := m.approvalLines()
		n := max(1, m.height-5-max(0, m.mascotHeight()-1))
		page := min(m.approvalPage, m.approvalPages()-1)
		from := min(len(lines), page*n)
		title := m.mascotPanel(fmt.Sprintf("Approval required — page %d/%d", page+1, m.approvalPages()))
		return fmt.Sprintf("%s\n%s\nPgUp/PgDn • y allow on last page • n deny • Esc cancel\n", title, strings.Join(lines[from:min(len(lines), from+n)], "\n"))
	}
	status := fmt.Sprintf("%s | %s | context %s", m.cfg.model, m.cfg.mode, m.contextStatus())
	if m.usage.Known {
		status += fmt.Sprintf(" | last usage %d in / %d out", m.usage.InputTokens, m.usage.OutputTokens)
	}
	if m.transcript.truncated {
		status += " | older display omitted"
	}
	if m.contextBytes >= m.cfg.contextBytes*8/10 && m.cfg.contextBytes > 0 {
		status += " | near budget"
	}
	inputLines := m.promptLines()
	lines, rows, start := m.conversation(inputLines)
	visible := lines[start:min(len(lines), start+rows)]
	body := strings.Join(visible, "\n")
	if len(visible) > 0 {
		body += "\n"
	}
	body += strings.Repeat("\n", rows-len(visible))
	return renderHeader("GoCode  ·  "+terminalText(status), m.width) + "\n" + body + m.mascotPanel(renderInput(strings.Join(inputLines, "\n"))) + "\n" + renderFooter("Enter submit · ↑↓ scroll · /help · Ctrl+O details", m.width) + "\n"
}

func (m *terminalModel) promptLines() []string {
	input := "> " + string(m.input[:m.cursor]) + "▌" + string(m.input[m.cursor:])
	if m.io != nil {
		input = m.activity + " · local I/O"
	} else if m.run != nil {
		frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		input = fmt.Sprintf("%s %s · %s · Esc cancel", frames[m.frame%len(frames)], m.activity, time.Since(m.started).Truncate(time.Second))
	}
	inputWidth := max(1, m.width-4-m.mascotWidth())
	inputLines := wrapLines(input, inputWidth)
	if len(inputLines) > 4 {
		cursorLine := len(wrapLines("> "+string(m.input[:m.cursor])+"▌", inputWidth)) - 1
		start := max(0, min(cursorLine-3, len(inputLines)-4))
		inputLines = inputLines[start : start+4]
	}
	return inputLines
}

func measureSessionContext(cfg config, p provider.Provider, s *session) int {
	instructions, err := loadInstructions(cfg.home, cfg.cwd)
	if err != nil {
		return -1
	}
	a, err := newAgent(cfg, p, nil, agent.Limits{})
	if err != nil {
		return -1
	}
	size, err := a.MeasureConversation(agent.ConversationInput{History: s.history, Instructions: instructions})
	if err != nil {
		return -1
	}
	return size
}

type approvalPreview struct {
	request *approvalRequest
	width   int
	lines   []string
}

func (m *terminalModel) clearApproval() {
	m.approval = nil
	m.preview = approvalPreview{}
}

func (m *terminalModel) contextStatus() string {
	if m.contextBytes < 0 {
		return fmt.Sprintf("unknown / %d B", m.cfg.contextBytes)
	}
	return fmt.Sprintf("%d/%d B", m.contextBytes, m.cfg.contextBytes)
}

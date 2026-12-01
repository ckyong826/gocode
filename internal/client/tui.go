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
	verbose      bool
	activity     string
	started      time.Time
	frame        int
	width        int
	height       int
	scroll       int
	approvalPage int
	contextBytes int
	usage        provider.Usage
	quitting     bool
	cancelling   bool
	err          error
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
	defer func() {
		if m.session != s {
			runErr = errors.Join(runErr, m.session.Close())
		}
	}()
	defer func() {
		if m.run != nil {
			m.run.Cancel()
			m.run.Wait()
			runErr = errors.Join(runErr, m.session.abort())
		}
	}()
	_, err = tea.NewProgram(m, tea.WithContext(ctx), tea.WithoutSignalHandler(), tea.WithInput(os.Stdin), tea.WithOutput(out), tea.WithAltScreen()).Run()
	return errors.Join(err, m.err)
}

func (m *terminalModel) Init() tea.Cmd { return nil }

func (m *terminalModel) appendLog(text string) {
	m.transcript.add(entryInfo, text)
}

func (m *terminalModel) appendEntry(kind entryKind, text string) {
	m.transcript.add(kind, text)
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
					m.appendEntry(entryTool, b.Call.Name+" "+b.Call.ArgumentsJSON)
				}
			}
		case provider.RoleTool:
			result := msg.Content[0].Result
			status := "succeeded"
			if result.IsError {
				status = "error"
			}
			m.appendEntry(entryOutput, "["+status+"] "+result.Content)
		}
	}
	m.historyIndex = len(m.inputHistory)
	m.refreshContext()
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
	instructions, err := loadInstructions(cfg.home, cfg.cwd)
	if err != nil {
		m.appendLog("\n" + err.Error() + "\n")
		return nil
	}
	cfg.instructions = instructions
	if err := m.session.begin(prompt); err != nil {
		m.appendLog("\n" + err.Error() + "\n")
		return nil
	}
	run, err := startRun(m.ctx, cfg, m.p, true)
	if err != nil {
		m.appendLog("\n" + errors.Join(err, m.session.abort()).Error() + "\n")
		return nil
	}
	m.appendEntry(entryUser, prompt)
	m.run, m.approval = run, nil
	m.started, m.frame, m.activity, m.scroll = time.Now(), 0, "Connecting", 0
	m.cancelling = false
	return tea.Batch(receiveEvent(run), tickSpinner(run))
}

func (m *terminalModel) command(text string) tea.Cmd {
	command, arg, _ := strings.Cut(text, " ")
	arg = strings.TrimSpace(arg)
	switch command {
	case "/help":
		m.appendLog("\n/help  /new  /resume ID  /model [name]  /status  /thinking  /exit\nCtrl+O expands reasoning and tool details. Enter submits; Ctrl+J adds a newline; arrows edit/history; PgUp/PgDn scroll.\n")
	case "/new", "/resume":
		dir := filepath.Join(m.cfg.home, "sessions")
		var s *session
		var err error
		if command == "/new" {
			s, err = createSession(dir, m.cfg.cwd)
		} else {
			if arg == m.session.id {
				return nil
			}
			s, err = resumeSession(dir, m.cfg.cwd, arg)
		}
		if err != nil {
			m.appendLog("\n" + err.Error() + "\n")
			return nil
		}
		if err := m.session.Close(); err != nil {
			s.Close()
			m.err = err
			return tea.Quit
		}
		m.session = s
		m.restoreView()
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
	case spinnerTick:
		if m.run != nil && msg.run == m.run {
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
		if msg.done {
			result := m.run.Wait()
			err := finishSessionRun(m.session, result)
			m.run, m.approval = nil, nil
			if err == nil {
				m.contextBytes = result.Conversation.ContextBytes
				m.usage = result.Conversation.Usage
			} else {
				m.refreshContext()
				m.usage = m.session.usage
			}
			m.activity = ""
			m.cancelling = false
			m.appendLog("[" + string(result.Status) + "]")
			if err != nil {
				m.appendLog(err.Error() + "\nInspect workspace; failed turns are not replayed.\n")
			}
			if m.quitting {
				return m, tea.Quit
			}
			return m, nil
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
				m.appendEntry(entryAnswer, e.Text)
			case agent.ToolRequested:
				m.activity = "Tool requested: " + terminalText(e.Call.Name)
				m.appendEntry(entryTool, e.Call.Name+" "+e.Call.ArgumentsJSON)
			case agent.ToolOutputDelta:
				m.activity = "Running tool: " + e.Output.Stream
				m.appendEntry(entryToolStream, e.Output.Text)
			case agent.ToolCompleted:
				m.approval = nil
				m.activity = "Tool " + string(e.Result.Status)
				m.appendEntry(entryOutput, "["+string(e.Result.Status)+"] "+e.Result.Content)
			case agent.ContextMeasured:
				m.contextBytes = e.ContextBytes
			case agent.ModelUsage:
				m.usage = e.Usage
			}
		}
		return m, receiveEvent(m.run)
	case tea.KeyMsg:
		key := msg.String()
		if key == "ctrl+c" || key == "esc" || key == "ctrl+d" {
			if m.run != nil {
				m.run.Cancel()
				m.approval = nil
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
			case "pgup":
				m.approvalPage = max(0, m.approvalPage-1)
			case "pgdown":
				m.approvalPage = min(m.approvalPage+1, m.approvalPages()-1)
			case "y", "n":
				// Require the last page of a long request before permitting it.
				if key == "n" || m.approvalPage == m.approvalPages()-1 {
					m.approval.Respond(key == "y")
					m.approval = nil
					m.activity = "Decision submitted"
				}
			}
			return m, nil
		}
		if key == "ctrl+o" {
			m.verbose = !m.verbose
			m.scroll = 0
			return m, nil
		}
		if key == "pgup" || key == "pgdown" {
			if key == "pgup" {
				m.scroll += max(1, m.height/2)
			} else {
				m.scroll = max(0, m.scroll-max(1, m.height/2))
			}
			m.scroll = min(m.scroll, len(m.transcript.lines(max(1, m.width-2), m.verbose)))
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
	return wrapLines(text, max(1, m.width-2))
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
	n := max(1, m.height-5)
	return max(1, (len(m.approvalLines())+n-1)/n)
}

func (m *terminalModel) View() string {
	if m.approval != nil {
		lines := m.approvalLines()
		n := max(1, m.height-5)
		page := min(m.approvalPage, m.approvalPages()-1)
		from := min(len(lines), page*n)
		return fmt.Sprintf("Approval required — page %d/%d\n%s\nPgUp/PgDn • y allow on last page • n deny • Esc cancel\n", page+1, m.approvalPages(), strings.Join(lines[from:min(len(lines), from+n)], "\n"))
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
	input := "> " + string(m.input[:m.cursor]) + "▌" + string(m.input[m.cursor:])
	if m.run != nil {
		frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		input = fmt.Sprintf("%s %s · %s · Esc cancel", frames[m.frame%len(frames)], m.activity, time.Since(m.started).Truncate(time.Second))
	}
	inputLines := wrapLines(input, max(1, m.width-2))
	if len(inputLines) > 4 {
		cursorLine := len(wrapLines("> "+string(m.input[:m.cursor])+"▌", max(1, m.width-2))) - 1
		start := max(0, min(cursorLine-3, len(inputLines)-4))
		inputLines = inputLines[start : start+4]
	}
	lines := m.transcript.lines(max(1, m.width-2), m.verbose)
	end := max(0, len(lines)-min(m.scroll, max(0, len(lines)-1)))
	start := max(0, end-max(1, m.height-len(inputLines)-4))
	return renderHeader("GoCode  ·  "+terminalText(status), m.width) + "\n" + strings.Join(lines[start:end], "\n") + "\n" + renderInput(strings.Join(inputLines, "\n")) + "\n" + renderFooter("Enter submit · /help · Ctrl+O details", m.width) + "\n"
}

func (m *terminalModel) refreshContext() {
	m.contextBytes = -1
	instructions, err := loadInstructions(m.cfg.home, m.cfg.cwd)
	if err != nil {
		return
	}
	a, err := newAgent(m.cfg, m.p, nil, agent.Limits{})
	if err != nil {
		return
	}
	size, err := a.MeasureConversation(agent.ConversationInput{History: m.session.history, Instructions: instructions})
	if err == nil {
		m.contextBytes = size
	}
}

func (m *terminalModel) contextStatus() string {
	if m.contextBytes < 0 {
		return fmt.Sprintf("unknown / %d B", m.cfg.contextBytes)
	}
	return fmt.Sprintf("%d/%d B", m.contextBytes, m.cfg.contextBytes)
}

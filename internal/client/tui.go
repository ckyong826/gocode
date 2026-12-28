package client

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ckyong826/gocode/internal/tool"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
	sessionstore "github.com/ckyong826/gocode/internal/session"
	"github.com/mattn/go-runewidth"
)

const maxInputBytes = 64 << 10
const maxDisplayRunes = 128 << 10

type terminalModel struct {
	ctx            context.Context
	cfg            config
	p              provider.Provider
	session        *sessionstore.Session
	run            *runHandle
	approval       *approvalRequest
	input          []rune
	draftNotice    string
	editingDraft   bool
	cursor         int
	undo, redo     []draftSnapshot
	inputHistory   []string
	historySearch  *promptSearch
	historyIndex   int
	historyDraft   string
	historyCursor  int
	mentions       mentionState
	menuIndex      int
	menuDismissed  bool
	transcript     transcript
	pendingText    strings.Builder
	verbose        bool
	activity       string
	started        time.Time
	frame          int
	blink          bool
	width          int
	height         int
	scroll         int // One-based top row when scrolled; zero follows the tail.
	approvalPage   int
	approvalChoice string
	sessionGrants  map[[32]byte]bool
	contextBytes   int
	contextTokens  int
	contextLimit   int
	usage          provider.Usage
	quitting       bool
	cancelling     bool
	err            error
	io             *localIO
	preview        approvalPreview
	picker         *sessionPicker
	wizard         *setupWizard
}

const maxEventBatch = 32

type nextEvent struct {
	run   *runHandle
	event clientEvent
	done  bool
}

type nextEventBatch struct {
	run    *runHandle
	events []clientEvent
	done   bool
}

func receiveEvent(run *runHandle) tea.Cmd {
	return func() tea.Msg {
		first, ok := <-run.events
		if !ok {
			return nextEvent{run: run, done: true}
		}
		if first.approval != nil {
			return nextEvent{run: run, event: first}
		}
		batch, done := drainEvents(run.events, first)
		if len(batch) == 1 && !done {
			return nextEvent{run: run, event: first}
		}
		return nextEventBatch{run: run, events: batch, done: done}
	}
}

// drainEvents collects immediately available events after first without
// blocking. It stops at an approval request, a full batch, or channel close.
func drainEvents(events <-chan clientEvent, first clientEvent) (batch []clientEvent, closed bool) {
	batch = []clientEvent{first}
	for len(batch) <= maxEventBatch && batch[len(batch)-1].approval == nil {
		select {
		case ev, ok := <-events:
			if !ok {
				return batch, true
			}
			batch = append(batch, ev)
		default:
			return batch, false
		}
	}
	return batch, false
}

func runInteractive(ctx context.Context, cfg config, p provider.Provider, s *sessionstore.Session, out io.Writer) (runErr error) {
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
			abortErr := m.session.Abort()
			if m.run.finishJournal != nil {
				abortErr = errors.Join(abortErr, m.run.finishJournal(agent.RunCancelled, abortErr))
			}
			runErr = errors.Join(runErr, abortErr)
		}
	}()
	_, err = tea.NewProgram(m, tea.WithContext(ctx), tea.WithoutSignalHandler(), tea.WithInput(os.Stdin), tea.WithOutput(out), tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	if cfg.printTranscript {
		err = errors.Join(err, m.printScrollback(out))
	}
	return errors.Join(err, m.err)
}

type startupNotice string

type blinkTick struct{}

func nextBlink(delay time.Duration) tea.Cmd {
	return tea.Tick(delay, func(time.Time) tea.Msg { return blinkTick{} })
}

func (m *terminalModel) Init() tea.Cmd {
	check, home, ctx := m.cfg.startupCheck, m.cfg.home, m.ctx
	blink := nextBlink(900 * time.Millisecond)
	if check == nil {
		return blink
	}
	return tea.Batch(blink, func() tea.Msg { return startupNotice(check(ctx, home)) })
}

func (m *terminalModel) flushText() {
	m.appendEntry(entryAnswer, m.pendingText.String())
	m.pendingText.Reset()
}

func (m *terminalModel) finishRunIO() tea.Cmd {
	run, s, cfg, p := m.run, m.session, m.cfg, m.p
	m.clearApproval()
	m.activity = "Saving session"
	return m.startIO(ioSave, func(_ context.Context) localIOResult {
		result := run.Wait()
		err := finishSessionRun(s, result)
		if run.finishJournal != nil {
			err = errors.Join(err, run.finishJournal(result.Status, err))
		}
		size := result.Conversation.ContextBytes
		if err != nil {
			size = measureSessionContext(cfg, p, s)
		}
		return localIOResult{runResult: result, err: err, contextBytes: size}
	})
}

func (m *terminalModel) applyClientEvent(ev clientEvent) {
	if ev.approval != nil || ev.agent.Type != agent.TextDelta {
		m.flushText()
	}
	if m.cancelling {
		return
	}
	if ev.approval != nil {
		if ev.approval.ctx.Err() != nil {
			return
		}
		request := ev.approval
		if id, ok := request.grantIdentity(); ok && m.sessionGrants[id] && request.Respond(true) {
			m.activity = "Approved for this session"
			m.transcript.updateTool(request.Call.ID, func(x *toolDisplay) { x.status = "session approved" })
			return
		}
		m.approval, m.approvalPage, m.approvalChoice = request, 0, ""
		m.activity = "Awaiting approval"
		m.transcript.updateTool(m.approval.Call.ID, func(x *toolDisplay) { x.status = "awaiting approval" })
		return
	}
	e := ev.agent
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
		if m.pendingText.Len() >= 32<<10 {
			m.flushText()
		}
	case agent.ToolRequested:
		m.activity = terminalText(toolAction(e.Call.Name) + " " + toolTarget(e.Call))
		m.transcript.requestTool(e.Call)
	case agent.ToolOutputDelta:
		if activity := m.transcript.toolOutput(e.Output); activity != "" {
			m.activity = activity
		}
	case agent.ToolCompleted:
		m.clearApproval()
		m.activity = "Tool " + string(e.Result.Status)
		m.transcript.finishTool(e.Result.CallID, string(e.Result.Status), e.Result.Content)
	case agent.ContextMeasured:
		m.contextBytes = e.ContextBytes
		m.contextTokens, m.contextLimit = e.ContextTokens, e.ContextTokenLimit
	case agent.ContextReduced:
		m.appendLog("[context] " + terminalText(e.Text))
	case agent.ContextWarning:
		m.appendLog("[context warning] " + terminalText(e.Text))
	case agent.ModelUsage:
		m.usage = e.Usage
	}
}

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
	m.sessionGrants = nil
	m.transcript = transcript{}
	m.pendingText.Reset()
	m.scroll = 0
	m.undo, m.redo = nil, nil
	m.historySearch = nil
	m.inputHistory = nil
	m.historyDraft, m.historyCursor = "", 0
	m.resetMenu()
	m.contextBytes = -1
	m.contextTokens, m.contextLimit = 0, 0
	m.usage = m.session.Usage()
	m.appendLog("Workspace: " + m.cfg.cwd + "\nSession: " + m.session.ID() + "\n")
	m.appendLog("Local session history includes prompts, reasoning and tool results. Do not enter secrets.\n")
	if string(m.cfg.mode) == "full-access" {
		m.appendLog("Warning: full-access permits unsandboxed shell commands and file changes.\n")
	}
	for _, msg := range m.session.History() {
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
	if m.session.Interrupted() {
		m.appendLog("\nPrevious run interrupted; inspect workspace changes. No tools replayed.\n")
	}
}

func (m *terminalModel) submit() tea.Cmd {
	prompt := string(m.input)
	command := strings.TrimSpace(prompt)
	if command == "" {
		return nil
	}
	m.input, m.cursor = nil, 0
	m.undo, m.redo = nil, nil
	m.resetMenu()
	m.historyDraft, m.historyCursor = "", 0
	if strings.HasPrefix(command, "/") {
		return m.command(command)
	}
	m.inputHistory = append(m.inputHistory, prompt)
	m.historyIndex = len(m.inputHistory)
	cfg := m.cfg
	cfg.prompt, cfg.history = prompt, m.session.History()
	cfg.sessionID = m.session.ID()
	s, provider := m.session, m.p
	m.started, m.frame, m.activity, m.scroll = time.Now(), 0, "Preparing session", 0
	m.cancelling = false
	return m.startIO(ioPrepare, func(ctx context.Context) localIOResult {
		instructions, err := tool.LoadInstructions(cfg.home, cfg.cwd)
		if err != nil {
			return localIOResult{err: err}
		}
		if err := ctx.Err(); err != nil {
			return localIOResult{err: err}
		}
		cfg.instructions = instructions
		if err := s.Begin(prompt); err != nil {
			return localIOResult{err: err}
		}
		if err := openRunJournal(s.Directory(), &cfg); err != nil {
			return localIOResult{err: errors.Join(fmt.Errorf("save accepted input: %w", err), s.Abort())}
		}
		if err := openRunBudget(s.Directory(), &cfg, provider); err != nil {
			return localIOResult{err: errors.Join(err, s.Abort(), finishRunJournal(cfg, agent.RunFailed, err))}
		}
		run, err := startRun(ctx, cfg, provider, true)
		if err != nil {
			return localIOResult{err: errors.Join(err, s.Abort(), finishRunJournal(cfg, agent.RunFailed, err))}
		}
		run.finishJournal = func(status agent.EventType, err error) error {
			return finishRunJournal(cfg, status, err)
		}
		return localIOResult{run: run, prompt: prompt}
	})
}

func (m *terminalModel) command(text string) tea.Cmd {
	command, arg, _ := strings.Cut(text, " ")
	arg = strings.TrimSpace(arg)
	switch lookupSlash(command) {
	case slashHelp:
		m.appendLog(slashHelpText())
	case slashPermissions:
		switch arg {
		case "":
			m.appendLog(fmt.Sprintf("Exact-action session approvals: %d. Use /permissions clear to revoke all.", len(m.sessionGrants)))
		case "clear":
			m.sessionGrants = nil
			m.appendLog("All session approvals revoked.")
		default:
			m.appendLog("Usage: /permissions [clear]")
		}
	case slashNew, slashResume:
		if command == "/resume" && arg == "" {
			dir, root := filepath.Join(m.cfg.home, "sessions"), m.cfg.cwd
			m.activity = "Finding sessions"
			return m.startIO(ioList, func(ctx context.Context) localIOResult {
				sessions, err := sessionstore.List(ctx, dir, root, terminalText)
				return localIOResult{sessions: sessions, err: err}
			})
		}
		if command == "/resume" && arg == m.session.ID() {
			return nil
		}
		dir, cfg, previous, p := filepath.Join(m.cfg.home, "sessions"), m.cfg, m.session, m.p
		m.activity = "Loading session"
		return m.startIO(ioSwitch, func(ctx context.Context) localIOResult {
			var next *sessionstore.Session
			var err error
			if command == "/new" {
				next, err = sessionstore.Create(dir, cfg.cwd)
			} else {
				next, err = resumeJournalSession(dir, cfg.cwd, arg)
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
			var info string
			if command == "/resume" {
				if resume, rErr := loadSessionResumeDiagnostics(cfg, p, next); rErr == nil && resume != nil {
					info = formatResumeDiagnostics(resume)
				}
			}
			return localIOResult{session: next, contextBytes: measureSessionContext(cfg, p, next), info: info}
		})
	case slashProvider, slashLogin:
		if m.run != nil || m.io != nil || m.approval != nil {
			return nil
		}
		if arg != "" {
			m.appendLog("Run " + command + " without arguments. Never enter an API key in the composer.")
			return nil
		}
		m.wizard = &setupWizard{choice: setupChoice{dialect: m.cfg.dialect, model: m.cfg.model, persist: true}, loginOnly: command == "/login"}
		if m.wizard.loginOnly {
			m.wizard.stage = 2
		}
	case slashConfig:
		m.appendLog(fmt.Sprintf("Provider: %s\nModel: %s\nMode: %s\nThinking: %s\nAPI keys are not displayed. Use /provider or /login to configure.", m.cfg.dialect, terminalText(m.cfg.model), m.cfg.mode, m.thinkingStatus()))
	case slashModel:
		if arg == "" {
			m.appendLog("\nModel: " + m.cfg.model + "\n")
			return nil
		}
		if m.run != nil || m.io != nil || m.approval != nil {
			m.appendLog("\nCannot switch model during an active turn or approval; wait for a safe boundary.\n")
			return nil
		}
		next := m.cfg
		if next.model != arg {
			next.clearModelProfile()
		}
		next.model = arg
		p, err := openai.New(next.modelProviderConfig())
		if err != nil {
			m.appendLog("\n" + err.Error() + "\n")
			return nil
		}
		report, err := switchSessionModel(m.ctx, m.cfg, m.p, next, p, m.session)
		if err != nil {
			m.appendLog("\nModel switch rejected (previous valid state preserved): " + err.Error() + "\n")
			return nil
		}
		m.cfg, m.p = next, p
		m.contextTokens, m.contextLimit = 0, 0
		if report != nil {
			m.contextTokens, m.contextLimit = report.DestinationTokens, report.DestinationBudget.Hard
			m.appendLog(fmt.Sprintf("\nModel: %s (migrated %d protected original(s), stripped %d opaque block(s), tokens %d/%d)\n",
				arg, report.PreservedOriginals, report.StrippedOpaqueBlocks, report.DestinationTokens, report.DestinationBudget.Hard))
		} else {
			m.appendLog("\nModel: " + arg + "\n")
		}
	case slashThinking:
		if arg == "" {
			m.appendLog("Thinking: " + m.thinkingStatus())
			return nil
		}
		if arg != "on" && arg != "off" {
			m.appendLog("Usage: /thinking on|off")
			return nil
		}
		next := m.cfg.modelProviderConfig()
		next.Thinking = arg == "on"
		p, err := openai.New(next)
		if err != nil {
			m.appendLog(err.Error())
			return nil
		}
		m.cfg.thinking, m.p = arg == "on", p
		m.contextTokens, m.contextLimit = 0, 0
		if m.cfg.thinking {
			m.verbose = true
			m.appendLog("Reasoning is saved locally and returned to DeepSeek. Use /new if older history is incompatible.")
		}
		m.appendLog("Thinking " + arg)
	case slashRename:
		if arg == "" || len(arg) > 256 || terminalText(arg) != arg || strings.ContainsAny(arg, "\r\n\t") {
			m.appendLog("Usage: /rename NAME (one line, up to 256 bytes)")
			return nil
		}
		dir, id := filepath.Join(m.cfg.home, "sessions"), m.session.ID()
		return m.startIO(ioRename, func(ctx context.Context) localIOResult {
			if err := ctx.Err(); err != nil {
				return localIOResult{err: err}
			}
			return localIOResult{err: sessionstore.SaveName(dir, id, arg)}
		})
	case slashStatus:
		m.appendLog(fmt.Sprintf("\nSession: %s\nWorkspace: %s\nModel: %s / %s\nLocal request budget: %s\nLast reported usage: %s\nThinking: %s\nMode: %s\n", m.session.ID(), m.cfg.cwd, m.cfg.dialect, m.cfg.model, m.contextStatus(), m.tokenStatus(), m.thinkingStatus(), m.cfg.mode))
	case slashContext:
		cfg, p, s := m.cfg, m.p, m.session
		m.activity = "Inspecting context"
		return m.startIO(ioContext, func(ctx context.Context) localIOResult {
			if err := ctx.Err(); err != nil {
				return localIOResult{err: err}
			}
			info, diag, err := inspectSessionContext(cfg, p, s)
			return localIOResult{info: info, contextBytes: diag.Bytes, contextTokens: diag.Tokens, contextLimit: diag.Budget.Hard, err: err}
		})
	case slashCompact:
		cfg, p, s, focus := m.cfg, m.p, m.session, arg
		m.activity = "Compacting context"
		return m.startIO(ioCompact, func(ctx context.Context) localIOResult {
			info, diag, err := runManualCompact(ctx, cfg, p, s, focus)
			return localIOResult{info: info, contextBytes: diag.Bytes, contextTokens: diag.Tokens, contextLimit: diag.Budget.Hard, err: err}
		})
	case slashTasks:
		cfg, p, s, subArg := m.cfg, m.p, m.session, arg
		m.activity = "Inspecting tasks"
		return m.startIO(ioTasks, func(ctx context.Context) localIOResult {
			if err := ctx.Err(); err != nil {
				return localIOResult{err: err}
			}
			info, err := runTasksCommand(cfg, p, s, subArg)
			return localIOResult{info: info, err: err}
		})
	case slashDetails:
		m.reflow(m.width, m.height, !m.verbose)
	case slashExit:
		return tea.Quit
	default:
		m.appendLog("\nUnknown command. Use /help.\n")
	}
	return nil
}

func (m *terminalModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.wizard != nil {
		if key, ok := msg.(tea.KeyMsg); ok {
			return m, m.configureKey(key)
		}
		if _, ok := msg.(tea.MouseMsg); ok {
			return m, nil
		}
	}
	if result, ok := msg.(mentionResult); ok {
		if result.key != "" && result.seq == m.mentions.seq && result.err == nil {
			if m.mentions.cache == nil || len(m.mentions.cache) >= maxMentionCacheEntries {
				m.mentions.cache = make(map[string]mentionCacheEntry)
			}
			m.mentions.cache[result.key] = mentionCacheEntry{paths: result.paths, fetched: time.Now()}
		}
		if result.seq == m.mentions.seq {
			m.mentions.paths = result.paths
			m.mentions.cachedText, m.mentions.cachedItems = "", nil
		}
		return m, nil
	}
	workspaceChanged := false
	switch event := msg.(type) {
	case nextEvent:
		workspaceChanged = event.run != nil && event.run == m.run && !event.done && event.event.agent.Type == agent.ToolCompleted
	case nextEventBatch:
		if event.run != nil && event.run == m.run {
			for _, ev := range event.events {
				if ev.agent.Type == agent.ToolCompleted {
					workspaceChanged = true
					break
				}
			}
		}
	case localIOFinished:
		workspaceChanged = event.task != nil && event.task == m.io
	}
	model, cmd := m.update(msg)
	if _, ok := msg.(tea.KeyMsg); ok || workspaceChanged {
		if search := m.refreshMentionPaths(workspaceChanged); search != nil {
			if cmd == nil {
				return model, search
			}
			return model, tea.Batch(cmd, search)
		}
	}
	return model, cmd
}

func (m *terminalModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case editedDraft:
		m.editingDraft = false
		if msg.err != nil {
			m.draftNotice = "Editor: " + terminalText(msg.err.Error())
		} else if msg.text != string(m.input) {
			m.rememberEdit()
			m.input = []rune(msg.text)
			m.cursor = len(m.input)
			m.resetMenu()
		}
		return m, m.refreshMentions()
	case startupNotice:
		if msg != "" {
			m.appendLog("\n" + terminalText(string(msg)) + "\n")
		}
		return m, nil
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
		if m.historySearch != nil && m.historySearch.transcript && m.width != msg.Width {
			m.historySearch = nil
		}
		oldWidth, oldHeight := m.approvalContentWidth(), m.approvalBodyHeight()
		m.reflow(max(20, msg.Width), max(8, msg.Height), m.verbose)
		if m.approval != nil && (oldWidth != m.approvalContentWidth() || oldHeight != m.approvalBodyHeight()) {
			// A new page layout invalidates the previous review position.
			// Preserve denial feedback, but never a pending approval.
			m.approvalPage = 0
			if m.approvalChoice != "reason" {
				m.approvalChoice = ""
			}
		}
	case nextEvent:
		if msg.run != m.run {
			return m, nil
		}
		if msg.done {
			m.flushText()
			return m, m.finishRunIO()
		}
		m.applyClientEvent(msg.event)
		return m, receiveEvent(m.run)
	case nextEventBatch:
		if msg.run != m.run {
			return m, nil
		}
		for _, ev := range msg.events {
			m.applyClientEvent(ev)
		}
		if msg.done {
			m.flushText()
			return m, m.finishRunIO()
		}
		return m, receiveEvent(m.run)
	case tea.MouseMsg:
		if m.picker != nil {
			switch msg.Button {
			case tea.MouseButtonWheelUp:
				m.picker.selected = max(0, m.picker.selected-3)
			case tea.MouseButtonWheelDown:
				m.picker.selected = min(max(0, len(m.picker.sessions)-1), m.picker.selected+3)
			}
			return m, nil
		}
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.scrollBy(-3)
		case tea.MouseButtonWheelDown:
			m.scrollBy(3)
		}
	case tea.KeyMsg:
		if m.editingDraft {
			return m, nil
		}
		if msg.Type == tea.KeyCtrlL {
			return m, tea.ClearScreen
		}
		m.draftNotice = ""
		if m.picker != nil {
			return m.pickerKey(msg)
		}
		key := msg.String()
		if m.io != nil {
			if key == "ctrl+c" || key == "esc" || key == "ctrl+d" {
				m.io.cancel()
				m.cancelling = true
				m.quitting = m.quitting || key == "ctrl+d" || (key == "ctrl+c" && m.io.kind == ioSwitch)
				m.activity = "Finishing local I/O"
			}
			return m, nil
		}
		if m.run == nil && m.approval == nil && (m.historySearch != nil || msg.Type == tea.KeyCtrlR || msg.Type == tea.KeyCtrlF) && msg.Type != tea.KeyCtrlD {
			m.searchHistoryKey(msg)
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
			if key == "esc" {
				m.menuDismissed = true
				return m, nil
			}
			if key == "ctrl+c" && len(m.input) != 0 {
				m.rememberEdit()
				m.input, m.cursor = nil, 0
				m.historyDraft, m.historyCursor = "", 0
				m.historyIndex = len(m.inputHistory)
				m.resetMenu()
				return m, nil
			}
			return m, tea.Quit
		}
		if m.approval != nil {
			if m.approvalChoice == "reason" {
				switch msg.Type {
				case tea.KeyEnter:
					key = "n"
				case tea.KeyBackspace:
					r := []rune(m.approval.reason)
					if len(r) > 0 {
						m.approval.reason = string(r[:len(r)-1])
					}
					return m, nil
				case tea.KeySpace, tea.KeyRunes:
					value := string(msg.Runes)
					if msg.Type == tea.KeySpace {
						value = " "
					}
					value = strings.NewReplacer("\n", " ", "\t", " ").Replace(terminalText(value))
					if len(m.approval.reason)+len(value) <= 512 {
						m.approval.reason += value
					}
					return m, nil
				default:
					return m, nil
				}
			}
			if msg.Paste {
				return m, nil
			}
			switch key {
			case "f", "3":
				m.approvalChoice = "reason"
				return m, nil
			case "s", "4":
				if _, ok := m.approval.grantIdentity(); ok && m.approvalPage == m.approvalPages()-1 {
					m.approvalChoice = "s"
				}
				return m, nil
			case "left", "1":
				m.approvalChoice = "y"
				return m, nil
			case "right", "2":
				m.approvalChoice = "n"
				return m, nil
			case "enter":
				key = m.approvalChoice
			}
			switch key {
			case "up", "pgup":
				m.approvalPage = max(0, m.approvalPage-1)
			case "down", "pgdown":
				m.approvalPage = min(m.approvalPage+1, m.approvalPages()-1)
			case "y", "n", "s":
				// Require the last page of a long request before permitting it.
				if key == "n" || m.approvalPage == m.approvalPages()-1 {
					id := m.approval.Call.ID
					accepted := m.approval.Respond(key != "n")
					if accepted {
						if key == "s" {
							if identity, ok := m.approval.grantIdentity(); ok {
								if m.sessionGrants == nil {
									m.sessionGrants = make(map[[32]byte]bool)
								}
								m.sessionGrants[identity] = true
							}
						}
						m.transcript.updateTool(id, func(x *toolDisplay) {
							if key != "n" {
								x.status = "approved"
							} else {
								x.status = "denied by user"
							}
						})
					}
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
		if key == "ctrl+z" || key == "ctrl+y" {
			if key == "ctrl+z" {
				m.restoreDraft(&m.undo, &m.redo)
			} else {
				m.restoreDraft(&m.redo, &m.undo)
			}
			return m, nil
		}
		if key == "ctrl+g" && m.run == nil {
			m.editingDraft = true
			return m, editDraft(m.ctx, m.cfg.cwd, string(m.input))
		}
		if key == "ctrl+end" {
			m.scroll = 0
			return m, nil
		}
		if key == "ctrl+o" {
			m.reflow(m.width, m.height, !m.verbose)
			return m, nil
		}
		if key == "pgup" || key == "pgdown" {
			delta := max(1, m.height/2)
			if key == "pgup" {
				delta = -delta
			}
			m.scrollBy(delta)
			return m, nil
		}
		if msg.Alt && (msg.Type == tea.KeyUp || msg.Type == tea.KeyDown) {
			delta := 1
			if msg.Type == tea.KeyUp {
				delta = -1
			}
			m.recall(delta)
			m.resetMenu()
			return m, nil
		}
		// The composer stays editable during execution. Enter never queues
		// or submits a second prompt while the existing turn owns the agent.
		if m.run != nil && msg.Type == tea.KeyEnter && !msg.Alt {
			return m, nil
		}
		if m.menuKey(msg) {
			return m, nil
		}
		m.resetMenu()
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
				m.rememberEdit()
				m.input = append(m.input[:m.cursor-1], m.input[m.cursor:]...)
				m.cursor--
			}
		case tea.KeyDelete:
			if m.cursor < len(m.input) {
				m.rememberEdit()
				m.input = append(m.input[:m.cursor], m.input[m.cursor+1:]...)
			}
		case tea.KeyLeft:
			if msg.Alt {
				m.moveWord(-1)
			} else {
				m.cursor = max(0, m.cursor-1)
			}
		case tea.KeyRight:
			if msg.Alt {
				m.moveWord(1)
			} else {
				m.cursor = min(len(m.input), m.cursor+1)
			}
		case tea.KeyHome, tea.KeyCtrlA:
			m.lineEdge(false)
		case tea.KeyEnd, tea.KeyCtrlE:
			m.lineEdge(true)
		case tea.KeyCtrlU:
			if m.cursor == 0 {
				break
			}
			m.rememberEdit()
			m.input = append([]rune(nil), m.input[m.cursor:]...)
			m.cursor = 0
		case tea.KeyUp, tea.KeyDown:
			delta := 1
			if msg.Type == tea.KeyUp {
				delta = -1
			}
			if !m.moveVertical(delta) {
				m.scrollBy(delta)
			}
		case tea.KeySpace:
			m.insert(" ")
		case tea.KeyRunes:
			text := string(msg.Runes)
			if msg.Paste {
				text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
			}
			m.insert(text)
		}
	}
	return m, nil
}

func (m *terminalModel) insert(text string) {
	text = terminalText(text)
	if text == "" {
		return
	}
	if len(string(m.input))+len(text) > maxInputBytes {
		m.draftNotice = fmt.Sprintf("Input exceeds %d KiB · shorten the paste or draft", maxInputBytes/1024)
		return
	}
	m.rememberEdit()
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
	width := m.approvalContentWidth()
	if m.preview.request == m.approval && m.preview.width == width {
		return m.preview.lines
	}
	call := m.approval.Call
	text := visibleApprovalText(call.ArgumentsJSON)
	var lines []string
	if call.Name == "edit" {
		var args struct {
			Path string `json:"path"`
			Old  string `json:"old_text"`
			New  string `json:"new_text"`
		}
		if json.Unmarshal([]byte(call.ArgumentsJSON), &args) == nil {
			lines = replacementPreview(args.Path, args.Old, args.New, width)
		}
	}
	if len(lines) == 0 {
		if target := toolTarget(call); target != "" {
			label := toolAction(call.Name)
			if call.Name == "shell" {
				label = "Run command:"
			} else if call.Name == "write" {
				label = "Write (create or replace)"
			}
			lines = wrapLines(label+" "+visibleApprovalText(target), width)
		}
	}
	if call.Name == "shell" {
		lines = append(lines, wrapLines("Shell runs with your OS permissions.", width)...)
	}
	lines = append(lines, styleLines(mutedStyle, wrapLines("Original arguments:", width))...)
	lines = append(lines, styleLines(mutedStyle, wrapLines(text, width))...)
	m.preview = approvalPreview{request: m.approval, width: width, lines: lines}
	return lines
}

func replacementPreview(path, old, replacement string, width int) []string {
	// Retain terminators while comparing so newline-only edits remain visible.
	before := strings.SplitAfter(old, "\n")
	after := strings.SplitAfter(replacement, "\n")
	if before[len(before)-1] == "" {
		before = before[:len(before)-1]
	}
	if after[len(after)-1] == "" {
		after = after[:len(after)-1]
	}
	for len(before) > 0 && len(after) > 0 && before[0] == after[0] {
		before, after = before[1:], after[1:]
	}
	for len(before) > 0 && len(after) > 0 && before[len(before)-1] == after[len(after)-1] {
		before, after = before[:len(before)-1], after[:len(after)-1]
	}
	lines := wrapLines(fmt.Sprintf("Replacement hunk +%d −%d · %s", len(after), len(before), visibleApprovalText(path)), width)
	for _, section := range []struct {
		prefix string
		rows   []string
	}{{"- ", before}, {"+ ", after}} {
		style := removedStyle
		if section.prefix == "+ " {
			style = addedStyle
		}
		for _, row := range section.rows {
			line := section.prefix + visibleApprovalText(strings.TrimSuffix(row, "\n"))
			lines = append(lines, styleLines(style, wrapLines(line, width))...)
			if !strings.HasSuffix(row, "\n") {
				lines = append(lines, wrapLines("  (fragment ends without newline)", width)...)
			}
		}
	}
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

// Use a real terminal frame when there is room for a readable review,
// two decision rows, the draft, footer and at least one transcript row.
// Very short terminals keep the same approval controls without a frame.
func (m *terminalModel) approvalFramed() bool {
	return m.height-m.mascotHeight() >= 11
}

func (m *terminalModel) approvalContentWidth() int {
	width := max(20, m.width)
	if m.approvalFramed() {
		return width - 4 // two borders and one cell of padding on each side
	}
	return width - 2
}

func (m *terminalModel) approvalBodyHeight() int {
	// Header, two choice rows, composer, footer and one transcript row.
	reserved := 6
	if m.approvalFramed() {
		reserved += 3 // top/bottom border and divider
	}
	return max(1, min(8, m.height-m.mascotHeight()-reserved))
}

func (m *terminalModel) approvalChoices(width int, reviewed bool) []string {
	if m.approvalChoice == "reason" {
		prefix := "Feedback: "
		// Keep the cursor and most recent input visible even in a narrow terminal.
		reason := []rune(m.approval.reason)
		for len(reason) > 0 && ansi.StringWidth(prefix+string(reason)+"▌") > width {
			reason = reason[1:]
		}
		return []string{
			renderFooter(prefix+string(reason)+"▌", width),
			renderFooter("Enter deny · Esc cancel", width),
		}
	}
	choice := func(key, label string, enabled bool) string {
		if !enabled {
			return mutedStyle.Render(label)
		}
		if m.approvalChoice == key {
			return headingStyle.Reverse(true).Render("[" + label + "]")
		}
		return label
	}
	allow, deny := "1 Allow once", "2 Deny"
	feedback, repeat := "3 Deny with feedback", "4 Repeat exact action (session)"
	if width < 32 {
		allow = "1 Allow"
	}
	if width < 58 {
		feedback, repeat = "3 Feedback", "4 Session"
	}
	if width < 24 {
		feedback, repeat = "3 Why", "4 Repeat"
	}
	if width < 18 {
		deny, feedback, repeat = "2 No", "3 Why", "4 Again"
	}
	if !reviewed {
		allow = "1 Review first"
		if width < 32 {
			allow = "1 Review"
		}
	}
	first := choice("y", allow, reviewed) + "  " + choice("n", deny, true)
	second := choice("reason", feedback, true)
	if _, ok := m.approval.grantIdentity(); ok {
		second += "  " + choice("s", repeat, reviewed)
	}
	return []string{ansi.Truncate(first, width, "…"), ansi.Truncate(second, width, "…")}
}

func (m *terminalModel) approvalPopup() []string {
	if m.approval == nil {
		return nil
	}
	width := m.approvalContentWidth()
	lines := m.approvalLines()
	n := m.approvalBodyHeight()
	pages := m.approvalPages()
	page := min(m.approvalPage, pages-1)
	from := min(len(lines), page*n)
	header := fmt.Sprintf("Approval required · %d/%d", page+1, pages)
	if width >= 48 {
		header += " · " + toolAction(m.approval.Call.Name)
	} else if ansi.StringWidth(header) > width {
		header = fmt.Sprintf("Approval %d/%d", page+1, pages)
	}
	result := []string{renderHeader(header, width)}
	result = append(result, lines[from:min(len(lines), from+n)]...)
	choices := m.approvalChoices(width, page == pages-1)
	if !m.approvalFramed() {
		return append(result, choices...)
	}
	return approvalFrame(result, choices, width)
}

// Frame already-wrapped rows without changing their ANSI styling. Padding
// uses terminal cell width, not bytes, so CJK and emoji do not shift borders.
func approvalFrame(body, choices []string, width int) []string {
	border := func(text string) string { return mutedStyle.Render(text) }
	horizontal := strings.Repeat("─", width+2)
	result := []string{border("╭" + horizontal + "╮")}
	appendRow := func(line string) {
		result = append(result, border("│")+" "+line+strings.Repeat(" ", max(0, width-ansi.StringWidth(line)))+" "+border("│"))
	}
	for _, line := range body {
		appendRow(line)
	}
	result = append(result, border("├"+horizontal+"┤"))
	for _, line := range choices {
		appendRow(line)
	}
	return append(result, border("╰"+horizontal+"╯"))
}

func (m *terminalModel) approvalPages() int {
	n := m.approvalBodyHeight()
	return max(1, (len(m.approvalLines())+n-1)/n)
}

func (m *terminalModel) View() string {
	if m.wizard != nil {
		lines := strings.Split(strings.TrimSuffix(m.wizard.View(), "\n"), "\n")
		for i := range lines {
			lines[i] = ansi.Truncate(lines[i], max(20, m.width), "…")
		}
		return strings.Join(lines[:min(max(8, m.height), len(lines))], "\n")
	}
	if m.picker != nil {
		return m.pickerView()
	}
	status := fmt.Sprintf("%s · %s", m.cfg.model, m.cfg.mode)
	if m.contextBytes >= 0 && m.cfg.contextBytes > 0 {
		percent := int64(m.contextBytes) * 100 / int64(m.cfg.contextBytes)
		budget := fmt.Sprintf("%d%% byte budget", percent)
		if percent >= 80 {
			status = budget + " · " + status
		} else {
			status += " · " + budget
		}
	}
	if m.transcript.truncated {
		status += " · older display omitted"
	}
	width := max(20, m.width)
	layout := m.conversationLayout()
	footer := "Enter send · / commands · Ctrl+R history · Ctrl+O details"
	if m.approval != nil {
		footer = "Enter confirm · PgUp/PgDn review · Esc cancel"
		if m.approvalPage < m.approvalPages()-1 {
			footer = "PgDn review · Esc cancel"
		} else if width < 48 {
			footer = "Enter confirm · Esc cancel"
		}
		if m.approvalChoice == "reason" {
			footer = "Enter deny · Esc cancel"
		} else if m.approvalChoice == "s" {
			footer = "Enter allow exact arguments again this session · Esc cancel"
		}
	} else if m.historySearch != nil {
		footer = "Ctrl+R older · Enter use prompt · Esc back"
		if m.historySearch.transcript {
			footer = "Ctrl+F older · Enter jump · Esc back"
		}
	} else if len(layout.menu) != 0 {
		footer = "↑↓ select · Tab/Enter complete · Esc close"
		if m.run != nil {
			footer = "↑↓ select · Tab complete · Esc cancel run"
		}
		if total := len(m.suggestions()); total > len(layout.menu) {
			footer = fmt.Sprintf("%d/%d · %s", min(m.menuIndex+1, total), total, footer)
		}
	} else if m.run != nil {
		footer = "Draft while running · Send after completion · Esc cancel"
	} else if m.io != nil {
		footer = "Finishing local I/O · Esc cancel"
	} else if m.scroll > 0 {
		footer = "Scrolled · Ctrl+End latest · Ctrl+O details"
	}
	if m.draftNotice != "" && m.approval == nil && m.historySearch == nil {
		footer = m.draftNotice
	}
	var view []string
	header := m.mascotPanel(renderHeader("GoCode  ·  "+terminalText(status), max(1, width-m.mascotWidth()-2)))
	view = append(view, strings.Split(header, "\n")...)
	view = append(view, layout.lines[layout.start:min(len(layout.lines), layout.start+layout.rows)]...)
	for len(view) < layout.rows+m.mascotHeight() {
		view = append(view, "")
	}
	view = append(view, styleLines(mutedStyle, layout.activity)...)
	view = append(view, layout.popup...)
	view = append(view, strings.Split(layout.panel, "\n")...)
	view = append(view, layout.menu...)
	view = append(view, renderFooter(footer, width))
	return strings.Join(view, "\n")
}

type conversationLayout struct {
	lines, activity, menu, popup []string
	panel                        string
	rows, start                  int
}

func (m *terminalModel) conversationLayout() conversationLayout {
	width, height := max(20, m.width), max(8, m.height)
	var layout conversationLayout
	if m.io != nil {
		layout.activity = wrapLines(m.activity+" · local I/O", width-2)
	} else if m.run != nil {
		frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		layout.activity = wrapLines(fmt.Sprintf("%s %s · %s · Esc cancel", frames[m.frame%len(frames)], time.Since(m.started).Truncate(time.Second), m.activity), width-2)
	}
	layout.activity = layout.activity[:min(2, len(layout.activity))]
	layout.popup = m.approvalPopup()
	if m.approval != nil {
		layout.activity = nil
	}
	input := m.composerLines(min(6, max(1, (height-len(layout.activity)-m.mascotHeight()-len(layout.popup))/3)))
	if m.approval != nil {
		input = []string{ansi.Truncate("› "+strings.ReplaceAll(string(m.input), "\n", " "), width-2, "…")}
	}
	if search := m.historySearch; search != nil {
		label, preview := "History", "No matching prompt"
		if search.transcript {
			label, preview = "Find", "No matching line"
		}
		if search.index >= 0 {
			preview = strings.Join(strings.Fields(terminalText(search.rows[search.index])), " ")
		}
		input = []string{ansi.Truncate(label+" › "+search.query, width-2, "…"), ansi.Truncate(preview, width-2, "…")}
	}
	layout.panel = renderInput(strings.Join(input, "\n"))
	panelHeight := strings.Count(layout.panel, "\n") + 1
	layout.menu = m.menuLines(width-2, max(0, min(len(slashCommands), height-panelHeight-len(layout.activity)-m.mascotHeight()-3)))
	layout.rows = max(0, height-panelHeight-len(layout.activity)-len(layout.menu)-len(layout.popup)-m.mascotHeight()-1)
	layout.lines = m.transcript.lines(width-2, m.verbose)
	layout.start = max(0, len(layout.lines)-layout.rows)
	if m.scroll > 0 {
		layout.start = min(layout.start, m.scroll-1)
	}
	return layout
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
	layout := m.conversationLayout()
	start := max(0, layout.start+delta)
	m.scroll = 0
	if start < len(layout.lines)-layout.rows {
		m.scroll = start + 1
	}
}

func measureSessionContext(cfg config, p provider.Provider, s *sessionstore.Session) int {
	instructions, err := tool.LoadInstructions(cfg.home, cfg.cwd)
	if err != nil {
		return -1
	}
	a, err := newAgent(cfg, p, nil, agent.Limits{})
	if err != nil {
		return -1
	}
	size, err := a.MeasureConversation(agent.ConversationInput{History: s.History(), Instructions: instructions})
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
	if m.contextLimit > 0 && m.contextTokens > 0 {
		return fmt.Sprintf("%d/%d B; last input estimate %d/%d tokens", m.contextBytes, m.cfg.contextBytes, m.contextTokens, m.contextLimit)
	}
	return fmt.Sprintf("%d/%d B", m.contextBytes, m.cfg.contextBytes)
}

func (m *terminalModel) tokenStatus() string {
	if !m.usage.Known {
		return "unavailable"
	}
	return fmt.Sprintf("%d input / %d output tokens", m.usage.InputTokens, m.usage.OutputTokens)
}

func (m *terminalModel) thinkingStatus() string {
	if !m.cfg.dialect.SupportsThinking() {
		return "unavailable for this provider"
	}
	if m.cfg.thinking {
		return "on"
	}
	return "off"
}

func (m *terminalModel) printScrollback(out io.Writer) error {
	if m.transcript.truncated {
		if _, err := fmt.Fprintln(out, "[Older display omitted]"); err != nil {
			return err
		}
	}
	for _, line := range m.transcript.lines(max(20, m.width)-2, m.verbose) {
		if _, err := fmt.Fprintln(out, ansi.Strip(line)); err != nil {
			return err
		}
	}
	return nil
}

// Only exact native edits are eligible: the executor checks that old_text
// matches uniquely and rechecks file content before replacement. A whole-file
// write has no old-content precondition, so it always needs fresh approval in
// default mode, even when its arguments match an earlier approved write.
// Session grants are bound to the exact arguments and observed guidance
// version. A new instruction version always requires a new authorization.
func (r *approvalRequest) grantIdentity() ([32]byte, bool) {
	id, ok := grantIdentity(r.Call)
	if !ok || r.guidance == "" {
		return id, ok
	}
	return sha256.Sum256(append(id[:], []byte(r.guidance)...)), true
}

func grantIdentity(call provider.ToolCall) ([32]byte, bool) {
	if call.Name != "edit" {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(call.Name + "\x00" + call.ArgumentsJSON)), true
}

func (m *terminalModel) reflow(width, height int, verbose bool) {
	if m.scroll == 0 || (width == m.width && verbose == m.verbose) {
		m.width, m.height, m.verbose = width, height, verbose
		return
	}
	start := m.conversationLayout().start
	var anchor *transcriptEntry
	for i := range m.transcript.entries {
		entry := &m.transcript.entries[i]
		if entry.startRow > start {
			break
		}
		if len(entry.cache) > 0 {
			anchor = entry
		}
	}
	m.width, m.height, m.verbose = width, height, verbose
	if anchor != nil {
		offset := start - anchor.startRow
		m.transcript.lines(max(20, m.width)-2, m.verbose)
		m.scroll = anchor.startRow + min(offset, max(0, len(anchor.cache)-1)) + 1
	}
}

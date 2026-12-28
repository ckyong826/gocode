package client

import (
	"strings"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

type slashAction uint8

const (
	slashHelp slashAction = iota + 1
	slashNew
	slashResume
	slashModel
	slashProvider
	slashLogin
	slashConfig
	slashThinking
	slashRename
	slashStatus
	slashContext
	slashCompact
	slashTasks
	slashDetails
	slashPermissions
	slashExit
)

type slashCommand struct {
	action                   slashAction
	name, usage, description string
}

var slashCommands = []slashCommand{
	{slashHelp, "/help", "/help", "Show commands and shortcuts"},
	{slashNew, "/new", "/new", "Start a new session"},
	{slashResume, "/resume", "/resume [ID]", "Browse sessions or resume by ID"},
	{slashRename, "/rename", "/rename NAME", "Name the current session"},
	{slashModel, "/model", "/model [name]", "Show or change active model"},
	{slashProvider, "/provider", "/provider", "Configure provider and model"},
	{slashLogin, "/login", "/login", "Enter a masked API key for active provider"},
	{slashConfig, "/config", "/config", "Show active configuration (no secrets)"},
	{slashThinking, "/thinking", "/thinking [on|off]", "Configure DeepSeek reasoning"},
	{slashStatus, "/status", "/status", "Show workspace, model and context"},
	{slashContext, "/context", "/context", "Show context budget, floor, headroom and reduction diagnostics"},
	{slashCompact, "/compact", "/compact [focus]", "Compact active context with optional focus"},
	{slashTasks, "/tasks", "/tasks [create|show|archive|reopen|close]", "Inspect or manage persistent tasks and resume diagnostics"},
	{slashDetails, "/details", "/details", "Toggle expanded tool output"},
	{slashPermissions, "/permissions", "/permissions [clear]", "Count or revoke session approvals"},
	{slashExit, "/exit", "/exit", "Exit GoCode"},
}

func lookupSlash(name string) slashAction {
	for _, c := range slashCommands {
		if c.name == name {
			return c.action
		}
	}
	return 0
}

func slashHelpText() string {
	var b strings.Builder
	b.WriteString("\nCommands:\n")
	for _, c := range slashCommands {
		b.WriteString(c.usage + " — " + c.description + "\n")
	}
	b.WriteString("\nEnter submit · Ctrl+J/Alt+Enter newline · ↑↓ navigate/scroll · Alt+↑↓ history · Ctrl+R search history · Ctrl+F find transcript · Tab complete\nHome/End line · Ctrl+A/E line · Ctrl+L redraw · Ctrl+G editor · Ctrl+Z/Y undo/redo · Ctrl+U clear before cursor · PgUp/PgDn transcript\nEsc close menu/cancel · Ctrl+O details · Ctrl+C clear/interrupt/exit\n")
	return b.String()
}

type completion struct {
	label, text, description string
}

func (m *terminalModel) suggestions() []completion {
	if m.historySearch != nil || m.menuDismissed || m.io != nil || m.approval != nil || m.cursor != len(m.input) {
		return nil
	}
	text := string(m.input)
	if !strings.HasPrefix(text, "/") {
		return m.mentionSuggestions(text)
	}
	if m.run != nil || strings.ContainsAny(text, "\n\t") {
		return nil
	}
	name, arg, hasArg := strings.Cut(text, " ")
	var result []completion
	if hasArg {
		if lookupSlash(name) == slashThinking {
			for _, value := range []string{"on", "off"} {
				if strings.HasPrefix(value, arg) {
					result = append(result, completion{name + " " + value, name + " " + value, "Set provider reasoning " + value})
				}
			}
		}
		return result
	}
	for _, c := range slashCommands {
		if strings.HasPrefix(c.name, name) {
			full := c.name
			if c.action == slashRename || c.action == slashResume || c.action == slashModel || c.action == slashThinking || c.action == slashCompact || c.action == slashTasks {
				full += " "
			}
			result = append(result, completion{c.usage, full, c.description})
		}
	}
	return result
}

func (m *terminalModel) complete(items []completion) {
	item := items[min(max(0, m.menuIndex), len(items)-1)]
	m.rememberEdit()
	m.input = []rune(item.text)
	m.cursor = len(m.input)
	m.menuIndex, m.menuDismissed = 0, false
	// Exact no-argument completion can be submitted on the next Enter.
	if !strings.HasSuffix(item.text, " ") && item.description != "directory" {
		m.menuDismissed = true
	}
}

func (m *terminalModel) menuKey(msg tea.KeyMsg) bool {
	items := m.suggestions()
	if len(items) == 0 {
		return false
	}
	i := min(max(0, m.menuIndex), len(items)-1)
	switch msg.Type {
	case tea.KeyUp:
		m.menuIndex = (i + len(items) - 1) % len(items)
	case tea.KeyDown:
		m.menuIndex = (i + 1) % len(items)
	case tea.KeyTab:
		m.complete(items)
	case tea.KeyEnter:
		if msg.Alt || strings.TrimSpace(items[i].text) == string(m.input) {
			return false
		}
		m.complete(items)
	default:
		return false
	}
	return true
}

func (m *terminalModel) menuLines(width, limit int) []string {
	items := m.suggestions()
	if len(items) == 0 || limit <= 0 {
		return nil
	}
	selected := min(max(0, m.menuIndex), len(items)-1)
	start := max(0, min(selected-limit+1, len(items)-limit))
	end := min(len(items), start+limit)
	var result []string
	for i := start; i < end; i++ {
		prefix := "  "
		if i == selected {
			prefix = "› "
		}
		line := ansi.Truncate(prefix+items[i].label+"  "+items[i].description, width, "…")
		if i == selected {
			line = headingStyle.Render(line)
		} else {
			line = mutedStyle.Render(line)
		}
		result = append(result, line)
	}
	return result
}

type cursorPoint struct{ row, col int }

// One layout for rendering and vertical movement, including soft wraps and
// wide runes. Cursor positions are rune boundaries, not byte offsets.
func composerLayout(input []rune, width int) ([]string, []cursorPoint) {
	width = max(2, width)
	var lines []string
	var line strings.Builder
	points := make([]cursorPoint, len(input)+1)
	row, col := 0, 0
	next := func() {
		lines = append(lines, line.String())
		line.Reset()
		row++
		col = 0
	}
	remaining := string(input)
	i := 0
	for len(remaining) > 0 {
		var cluster string
		w := 1
		if remaining[0] < utf8.RuneSelf && (len(remaining) == 1 || remaining[1] < utf8.RuneSelf) {
			cluster, remaining = remaining[:1], remaining[1:]
		} else {
			cluster, remaining, w, _ = uniseg.FirstGraphemeClusterInString(remaining, -1)
		}
		if cluster == "\n" {
			points[i] = cursorPoint{row, col}
			i++
			next()
			continue
		}
		if cluster == "\t" {
			w = 4
		}
		if col > 0 && col+w > width {
			next()
		}
		for range cluster {
			points[i] = cursorPoint{row, col}
			i++
		}
		if cluster == "\t" {
			line.WriteString("    ")
		} else {
			line.WriteString(cluster)
		}
		col += w
	}
	if col >= width {
		next()
	}
	points[len(input)] = cursorPoint{row, col}
	return append(lines, line.String()), points
}

func (m *terminalModel) composerWidth() int { return max(2, m.width-4) }

func (m *terminalModel) moveVertical(delta int) bool {
	_, points := composerLayout(m.input, m.composerWidth())
	pos := points[m.cursor]
	target := pos.row + delta
	if target < 0 || target > points[len(points)-1].row {
		return false
	}
	best, distance := m.cursor, int(^uint(0)>>1)
	for i, point := range points {
		if point.row != target {
			continue
		}
		d := point.col - pos.col
		if d < 0 {
			d = -d
		}
		if d < distance {
			best, distance = i, d
		}
	}
	m.cursor = best
	return true
}

func (m *terminalModel) lineEdge(end bool) {
	_, points := composerLayout(m.input, m.composerWidth())
	row := points[m.cursor].row
	for i, point := range points {
		if point.row == row {
			m.cursor = i
			if !end {
				return
			}
		}
	}
}

func (m *terminalModel) recall(delta int) {
	n := len(m.inputHistory)
	m.historyIndex = min(max(0, m.historyIndex), n)
	next := min(max(0, m.historyIndex+delta), n)
	if next == m.historyIndex {
		return
	}
	m.undo, m.redo = nil, nil
	if delta < 0 && m.historyIndex == n {
		m.historyDraft, m.historyCursor = string(m.input), m.cursor
	}
	m.historyIndex = next
	if m.historyIndex == n {
		m.input = []rune(m.historyDraft)
		m.cursor = min(m.historyCursor, len(m.input))
	} else {
		m.input = []rune(m.inputHistory[m.historyIndex])
		m.cursor = len(m.input)
	}
}

func (m *terminalModel) resetMenu() { m.menuIndex, m.menuDismissed = 0, false }

func (m *terminalModel) composerLines(limit int) []string {
	lines, points := composerLayout(m.input, m.composerWidth())
	pos := points[m.cursor]
	// Multiple editing positions can share a cell after combining marks.
	index := 0
	for i := m.cursor - 1; i >= 0 && points[i].row == pos.row; i-- {
		if m.input[i] == '\t' {
			index += 4
		} else {
			index += utf8.RuneLen(m.input[i])
		}
	}
	line := lines[pos.row]
	lines[pos.row] = line[:index] + "▌" + line[index:]
	for i := range lines {
		prefix := "  "
		if i == 0 {
			prefix = "› "
		}
		lines[i] = prefix + lines[i]
	}
	limit = max(1, limit)
	start := max(0, min(pos.row-limit+1, len(lines)-limit))
	return lines[start:min(len(lines), start+limit)]
}

func (m *terminalModel) moveWord(delta int) {
	if delta < 0 {
		for m.cursor > 0 && unicode.IsSpace(m.input[m.cursor-1]) {
			m.cursor--
		}
		for m.cursor > 0 && !unicode.IsSpace(m.input[m.cursor-1]) {
			m.cursor--
		}
	} else {
		for m.cursor < len(m.input) && !unicode.IsSpace(m.input[m.cursor]) {
			m.cursor++
		}
		for m.cursor < len(m.input) && unicode.IsSpace(m.input[m.cursor]) {
			m.cursor++
		}
	}
}

type draftSnapshot struct {
	text   string
	cursor int
}

func (m *terminalModel) rememberEdit() {
	m.redo = nil
	if len(m.undo) == 16 {
		m.undo = m.undo[1:]
	}
	m.undo = append(m.undo, draftSnapshot{string(m.input), m.cursor})
}

func (m *terminalModel) restoreDraft(from, to *[]draftSnapshot) {
	if len(*from) == 0 {
		return
	}
	i := len(*from) - 1
	state := (*from)[i]
	*from = (*from)[:i]
	*to = append(*to, draftSnapshot{string(m.input), m.cursor})
	m.input, m.cursor = []rune(state.text), state.cursor
	m.resetMenu()
}

type promptSearch struct {
	transcript bool
	rows       []string
	query      string
	index      int
}

func (m *terminalModel) searchHistoryKey(msg tea.KeyMsg) {
	var older bool
	s := m.historySearch
	if s == nil {
		s = &promptSearch{index: -1, rows: m.inputHistory, transcript: msg.Type == tea.KeyCtrlF}
		if s.transcript {
			lines := m.transcript.lines(max(20, m.width)-2, m.verbose)
			s.rows = make([]string, len(lines))
			for i, line := range lines {
				s.rows[i] = ansi.Strip(line)
			}
		}
		m.historySearch = s
	} else {
		switch msg.Type {
		case tea.KeyEsc, tea.KeyCtrlC:
			m.historySearch = nil
			return
		case tea.KeyEnter:
			if s.index >= 0 {
				if s.transcript {
					m.scroll = s.index + 1
					m.historySearch = nil
					return
				}
				m.rememberEdit()
				m.input = []rune(s.rows[s.index])
				m.cursor = len(m.input)
				m.historySearch = nil
				m.resetMenu()
			}
			return
		case tea.KeyCtrlR, tea.KeyCtrlF:
			if s.index <= 0 {
				return
			}
			older = true
		case tea.KeyBackspace:
			runes := []rune(s.query)
			if len(runes) > 0 {
				s.query = string(runes[:len(runes)-1])
			}
		case tea.KeySpace:
			if len(s.query) < maxInputBytes {
				s.query += " "
			}
		case tea.KeyRunes:
			add := strings.NewReplacer("\n", " ", "\t", " ").Replace(terminalText(string(msg.Runes)))
			if len(s.query)+len(add) <= maxInputBytes {
				s.query += add
			}
		default:
			return
		}
	}
	start := len(s.rows) - 1
	if older {
		start = s.index - 1
	}
	query := strings.ToLower(s.query)
	for i := start; i >= 0; i-- {
		if strings.Contains(strings.ToLower(s.rows[i]), query) {
			s.index = i
			return
		}
	}
	if !older {
		s.index = -1
	}
}

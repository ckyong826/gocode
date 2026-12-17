package client

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	sessionstore "github.com/ckyong826/gocode/internal/session"
)

type sessionPicker struct {
	sessions []sessionstore.Summary
	selected int
}

func (m *terminalModel) pickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	p := m.picker
	switch msg.Type {
	case tea.KeyEsc, tea.KeyCtrlC:
		m.picker = nil
	case tea.KeyCtrlD:
		m.picker = nil
		return m, tea.Quit
	case tea.KeyUp:
		p.selected = max(0, p.selected-1)
	case tea.KeyDown:
		p.selected = min(max(0, len(p.sessions)-1), p.selected+1)
	case tea.KeyPgUp:
		p.selected = max(0, p.selected-max(1, m.height-5))
	case tea.KeyPgDown:
		p.selected = min(max(0, len(p.sessions)-1), p.selected+max(1, m.height-5))
	case tea.KeyEnter:
		if len(p.sessions) != 0 {
			id := p.sessions[p.selected].ID
			m.picker = nil
			return m, m.command("/resume " + id)
		}
	}
	return m, nil
}

func (m *terminalModel) pickerView() string {
	p := m.picker
	width, height := max(20, m.width), max(8, m.height)
	limit := max(1, height-4)
	start := max(0, min(p.selected-limit+1, len(p.sessions)-limit))
	end := min(len(p.sessions), start+limit)
	lines := []string{renderHeader(fmt.Sprintf("Resume session · %d found", len(p.sessions)), width)}
	if len(p.sessions) == 0 {
		lines = append(lines, "No matching sessions.")
	}
	for i := start; i < end; i++ {
		s := p.sessions[i]
		label := s.Preview
		if label == "" {
			label = s.ID
		}
		if m.session != nil && s.ID == m.session.ID() {
			label = "(current) " + label
		}
		label = s.Modified.Local().Format("Jan 02 15:04") + "  " + label
		if i == p.selected {
			lines = append(lines, headingStyle.Render(ansi.Truncate("› "+label, width, "…")))
		} else {
			lines = append(lines, ansi.Truncate("  "+label, width, "…"))
		}
	}
	lines = append(lines, renderFooter("↑↓ select · Enter resume · Esc back", width))
	return strings.Join(lines, "\n") + "\n"
}

package client

import (
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func TestMascotPosesAndLayout(t *testing.T) {
	profile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(profile) })
	m := terminalModel{width: 80, height: 24}
	idle := m.mascotPanel("Ready")
	m.run = &runHandle{}
	frames := map[string]bool{}
	for i := 0; i < 8; i++ {
		m.frame = i
		panel := m.mascotPanel("Ready")
		if panel == idle || lipgloss.Height(panel) != 4 || lipgloss.Width(panel) != 19 {
			t.Fatalf("unexpected working pose at tick %d", i)
		}
		frames[panel] = true
	}
	if len(frames) != 3 {
		t.Fatalf("typing cycle used %d distinct poses", len(frames))
	}
	m.approval = &approvalRequest{}
	alert := m.mascotPanel("Ready")
	m.frame++
	if frames[alert] || alert == idle || alert != m.mascotPanel("Ready") {
		t.Fatal("approval needs a distinct, stationary pose")
	}
	m.height = 18
	if m.mascotHeight() != 1 || m.mascotPanel("Ready") == "Ready" {
		t.Fatal("short terminal should use the compact prompt")
	}
	m.height = 24
	lipgloss.SetColorProfile(termenv.Ascii)
	m.approval, m.run = nil, nil
	open := m.mascotPanel("Ready")
	_, cmd := m.Update(blinkTick{})
	if cmd == nil || m.Init() == nil || open == m.mascotPanel("Ready") || m.mascotHeight() != 1 {
		t.Fatal("monochrome idle mascot should blink")
	}
}

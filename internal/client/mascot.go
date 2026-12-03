package client

import (
	"strings"
	"sync"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// Two vertical pixels share one terminal cell. Dots inherit the terminal background.
var gopherPixels = [...]string{
	"..pbbpbbp...",
	".frwwpwwrf..",
	".ffkcckfff..",
	"..cckwccf...",
	".ffpddddpf..",
	".fcpdgddpc..",
	"..cpddggpc..",
	"..ffppppff..",
}

var gopherFrames = sync.OnceValue(func() [6]string {
	colors := map[byte]lipgloss.Color{
		'b': "#81C6FF", 'd': "#39304C", 'p': "#56366F", 'w': "#FFF8EC", 'f': "#ECA46A",
		'r': "#FF9EAC", 'c': "#FFE2BD", 'k': "#32203A",
		'g': "#82F680", 'y': "#FFD854",
	}
	var frames [6]string
	for pose := range frames {
		pixels := gopherPixels
		switch pose {
		case 1, 2, 3:
			pixels[2] = ".ffccccfff.."
			pixels[3] = "..ckcwkcf..."
			if pose == 1 {
				pixels[4] = ".fcpddddpf.."
				pixels[5] = ".ffpdgddpc.."
			}
			if pose == 3 {
				pixels[4] = ".ffpddddpc.."
				pixels[5] = ".fcpdgddpf.."
			}
		case 4:
			pixels[0] = "..pbbpbbp..y"
			pixels[1] = ".frwwpwwrf.y"
			pixels[3] = "..cckwccf..y"
		case 5:
			pixels[2] = ".ffpccpfff.."
		}
		var frame strings.Builder
		for y := 0; y < len(pixels); y += 2 {
			if y > 0 {
				frame.WriteByte('\n')
			}
			for x := range pixels[y] {
				top, upper := colors[pixels[y][x]]
				bottom, lower := colors[pixels[y+1][x]]
				style := lipgloss.NewStyle()
				switch {
				case upper && lower:
					frame.WriteString(style.Foreground(top).Background(bottom).Render("▀"))
				case upper:
					frame.WriteString(style.Foreground(top).Render("▀"))
				case lower:
					frame.WriteString(style.Foreground(bottom).Render("▄"))
				default:
					frame.WriteByte(' ')
				}
			}
		}
		frames[pose] = frame.String()
	}
	return frames
})

func (m *terminalModel) mascotHeight() int {
	if m.width >= 68 && m.height >= 24 && lipgloss.ColorProfile() != termenv.Ascii {
		return len(gopherPixels) / 2
	}
	return 1
}

var compactGopher = [...]string{"(o.o)", "(o.o)/", "(o.o)_", "\\(o.o)", "(O.O)!", "(-.-)"}

func (m *terminalModel) mascotWidth() int {
	if m.mascotHeight() == 1 {
		return 6
	}
	return len(gopherPixels[0])
}

func (m *terminalModel) mascotPanel(label string) string {
	pose := 0
	if m.approval != nil {
		pose = 4
	} else if m.run != nil && m.io == nil && !m.cancelling {
		pose = [...]int{1, 2, 3, 2}[(m.frame/2)%4]
	} else if m.run == nil && m.io == nil && m.blink {
		pose = 5
	}
	if m.mascotHeight() == 1 {
		return lipgloss.JoinHorizontal(lipgloss.Top, lipgloss.NewStyle().Width(6).Render(compactGopher[pose]), "  ", label)
	}
	return lipgloss.JoinHorizontal(lipgloss.Center, gopherFrames()[pose], "  ", label)
}

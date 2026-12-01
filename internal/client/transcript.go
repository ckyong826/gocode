package client

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type entryKind uint8

const (
	entryInfo entryKind = iota
	entryUser
	entryAnswer
	entryReasoning
	entryTool
	entryOutput
	entryToolStream
)

type transcriptEntry struct {
	kind         entryKind
	text         []rune
	cache        []string
	cacheWidth   int
	cacheVerbose bool
}

type transcript struct {
	entries   []transcriptEntry
	size      int
	boundary  bool
	renderer  *glamour.TermRenderer
	width     int
	truncated bool
}

func (t *transcript) add(kind entryKind, text string) {
	runes := []rune(terminalText(text))
	if len(runes) == 0 {
		return
	}
	n := len(t.entries)
	if !t.boundary && n > 0 && t.entries[n-1].kind == kind && (kind == entryAnswer || kind == entryReasoning || kind == entryToolStream) {
		e := &t.entries[n-1]
		e.text = append(e.text, runes...)
		e.cache = nil
	} else {
		t.entries = append(t.entries, transcriptEntry{kind: kind, text: runes})
	}
	t.boundary = false
	t.size += len(runes)
	for t.size > maxDisplayRunes || len(t.entries) > 2048 {
		t.truncated = true
		first := &t.entries[0]
		excess := t.size - maxDisplayRunes
		if excess > 0 && excess < len(first.text) && len(t.entries) <= 2048 {
			first.text = append([]rune(nil), first.text[excess:]...)
			first.cache = nil
			t.size -= excess
			break
		}
		t.size -= len(first.text)
		t.entries[0] = transcriptEntry{}
		t.entries = t.entries[1:]
	}
}

var sgr = regexp.MustCompile("\\x1b\\[[0-9;:]*m")

// Only renderer-generated SGR styling is allowed. Remove OSC hyperlinks,
// cursor movement and all other terminal controls from rendered output.
func safeStyled(text string) string {
	var b strings.Builder
	last := 0
	for _, loc := range sgr.FindAllStringIndex(text, -1) {
		b.WriteString(terminalText(ansi.Strip(text[last:loc[0]])))
		b.WriteString(text[loc[0]:loc[1]])
		last = loc[1]
	}
	b.WriteString(terminalText(ansi.Strip(text[last:])))
	return b.String()
}

func (t *transcript) lines(width int, verbose bool) []string {
	width = max(12, width)
	if t.width != width {
		t.width = width
		t.renderer, _ = glamour.NewTermRenderer(glamour.WithStylePath("dark"), glamour.WithWordWrap(width))
	}
	var result []string
	for i := range t.entries {
		e := &t.entries[i]
		if e.cache == nil || e.cacheWidth != width || e.cacheVerbose != verbose {
			e.cache = t.render(e, width, verbose)
			e.cacheWidth, e.cacheVerbose = width, verbose
		}
		result = append(result, e.cache...)
	}
	return result
}

var (
	headingStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("78"))
	mutedStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	inputStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("78"))
)

func renderHeader(s string, width int) string {
	return headingStyle.Render(ansi.Truncate(s, max(1, width), "…"))
}
func renderFooter(s string, width int) string {
	return mutedStyle.Render(ansi.Truncate(s, max(1, width), "…"))
}
func renderInput(s string) string { return inputStyle.Render(s) }

func (t *transcript) render(e *transcriptEntry, width int, verbose bool) []string {
	text := string(e.text)
	switch e.kind {
	case entryAnswer:
		if t.renderer != nil {
			// Rendering is cached per changed segment/width. Very large
			// blocks fall back to plain text to cap renderer work.
			if len(text) <= 32<<10 {
				if rendered, err := t.renderer.Render(text); err == nil {
					lines := strings.Split(strings.TrimRight(ansi.Hardwrap(safeStyled(rendered), width, true), "\n"), "\n")
					for i := range lines {
						lines[i] += "\x1b[0m"
					}
					return lines
				}
			}
		}
	case entryReasoning:
		if !verbose {
			text = "Thinking · " + ansi.Truncate(strings.ReplaceAll(text, "\n", " "), max(1, width-12), "…") + " (Ctrl+O)"
		} else {
			text = "Provider reasoning:\n" + text
		}
		return styleLines(mutedStyle, wrapLines(text, width))
	case entryUser:
		return styleLines(headingStyle, wrapLines("› "+text, width))
	case entryTool:
		if !verbose {
			name, _, _ := strings.Cut(text, " ")
			text = "◆ " + name
		} else {
			text = "◆ " + text
		}
	case entryToolStream:
		return styleLines(mutedStyle, wrapLines(text, width))
	case entryOutput:
		if !verbose {
			text = ansi.Truncate(strings.ReplaceAll(text, "\n", " "), width, "…")
		}
		return styleLines(mutedStyle, wrapLines(text, width))
	}
	return wrapLines(text, width)
}

func styleLines(style lipgloss.Style, lines []string) []string {
	for i := range lines {
		lines[i] = style.Render(lines[i])
	}
	return lines
}

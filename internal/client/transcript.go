package client

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/glamour"
	glamouransi "github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

type entryKind uint8

const (
	entryInfo entryKind = iota
	entryUser
	entryAnswer
	entryReasoning
	entryTool
)

type transcriptEntry struct {
	kind         entryKind
	text         []rune
	cache        []string
	startRow     int
	cacheWidth   int
	cacheVerbose bool
	execution    *toolDisplay
}

type transcript struct {
	entries   []transcriptEntry
	size      int
	boundary  bool
	renderer  *glamour.TermRenderer
	truncated bool
}

func (t *transcript) add(kind entryKind, text string) {
	runes := []rune(terminalText(text))
	if len(runes) == 0 {
		return
	}
	n := len(t.entries)
	if !t.boundary && n > 0 && t.entries[n-1].kind == kind && (kind == entryAnswer || kind == entryReasoning) {
		e := &t.entries[n-1]
		e.text = append(e.text, runes...)
		e.cache = nil
	} else {
		t.entries = append(t.entries, transcriptEntry{kind: kind, text: runes})
	}
	t.boundary = false
	t.size += len(runes)
	t.trim()
}

func (t *transcript) trim() {
	for t.size > maxDisplayRunes || len(t.entries) > 2048 {
		t.truncated = true
		first := &t.entries[0]
		excess := t.size - maxDisplayRunes
		if first.execution == nil && excess > 0 && excess < len(first.text) && len(t.entries) <= 2048 {
			first.text = append([]rune(nil), first.text[excess:]...)
			first.cache = nil
			t.size -= excess
			break
		}
		t.size -= first.size()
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
	if t.renderer == nil {
		style := styles.LightStyleConfig
		theme := "github"
		if lipgloss.HasDarkBackground() {
			style = styles.DarkStyleConfig
			theme = "dracula"
		}
		// Named themes avoid Glamour registering both palettes under one global name.
		style.CodeBlock.Chroma = nil
		if lipgloss.ColorProfile() != termenv.Ascii {
			style.CodeBlock.Theme = theme
		}
		style.Document = glamouransi.StyleBlock{}
		for _, heading := range []*glamouransi.StyleBlock{&style.H1, &style.H2, &style.H3, &style.H4, &style.H5, &style.H6} {
			*heading = glamouransi.StyleBlock{}
		}
		style.Code.Prefix, style.Code.Suffix, style.Code.BackgroundColor = "", "", nil
		// Wrap after rendering so code indentation survives narrow terminals.
		t.renderer, _ = glamour.NewTermRenderer(glamour.WithStyles(style), glamour.WithWordWrap(0), glamour.WithColorProfile(lipgloss.ColorProfile()))
	}
	var result []string
	for i := range t.entries {
		e := &t.entries[i]
		if e.cache == nil || e.cacheWidth != width || e.cacheVerbose != verbose {
			e.cache = t.render(e, width, verbose)
			e.cacheWidth, e.cacheVerbose = width, verbose
		}
		if len(result) > 0 && len(e.cache) > 0 && result[len(result)-1] != "" &&
			(e.kind == entryUser || e.kind == entryAnswer || t.entries[i-1].kind == entryAnswer) {
			result = append(result, "")
		}
		e.startRow = len(result)
		result = append(result, e.cache...)
	}
	return result
}

var (
	removedStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "124", Dark: "210"})
	addedStyle   = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "28", Dark: "114"})
	accentColor  = lipgloss.AdaptiveColor{Light: "22", Dark: "78"}
	headingStyle = lipgloss.NewStyle().Bold(true).Foreground(accentColor)
	mutedStyle   = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "240", Dark: "248"})
	inputStyle   = lipgloss.NewStyle().Foreground(accentColor)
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
					return markdownLines(rendered, width)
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
		lines := wrapLines(e.execution.render(verbose), width)
		if len(lines) == 0 {
			return lines
		}
		styleLines(mutedStyle, lines[1:])
		status, _, _ := strings.Cut(e.execution.status, " · ")
		switch status {
		case "succeeded":
			lines[0] = headingStyle.Render(lines[0])
		case "failed", "error", "denied", "cancelled", "interrupted":
			lines[0] = removedStyle.Bold(true).Render(lines[0])
		default:
			lines[0] = lipgloss.NewStyle().Bold(true).Render(lines[0])
		}
		return lines
	}
	return wrapLines(text, width)
}

func markdownLines(text string, width int) []string {
	text = strings.ReplaceAll(safeStyled(text), "\t", "    ")
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, " ")
		if ansi.StringWidth(line) > width {
			if !strings.HasPrefix(ansi.Strip(line), " ") {
				line = ansi.Wordwrap(line, width, "")
			}
			line = ansi.Hardwrap(line, width, true)
		}
		lines = append(lines, strings.Split(line, "\n")...)
	}
	const reset = "\x1b[0m"
	var active string
	for i, line := range lines {
		line = strings.TrimRight(line, " ")
		// Each row must render independently when the viewport clips adjacent rows.
		carry := active
		for _, seq := range sgr.FindAllString(line, -1) {
			if seq == reset || seq == "\x1b[m" {
				active = ""
			} else {
				active += seq
			}
		}
		if strings.TrimSpace(ansi.Strip(line)) == "" {
			lines[i] = ""
			continue
		}
		lines[i] = carry + line
		if active != "" {
			lines[i] += reset
		}
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func styleLines(style lipgloss.Style, lines []string) []string {
	for i := range lines {
		lines[i] = style.Render(lines[i])
	}
	return lines
}

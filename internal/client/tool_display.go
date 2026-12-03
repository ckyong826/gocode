package client

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
)

// The transcript owns one display entry per call. Live streams are provisional;
// completion replaces them with the canonical result, not another output block.
type toolDisplay struct {
	id, name, args string
	target         string
	status         string
	stdout, stderr string
	content        string
	complete       bool
}

func (e *transcriptEntry) size() int {
	if e.execution == nil {
		return len(e.text)
	}
	x := e.execution
	return utf8.RuneCountInString(x.id) + utf8.RuneCountInString(x.name) + utf8.RuneCountInString(x.args) +
		utf8.RuneCountInString(x.target) + utf8.RuneCountInString(x.status) + utf8.RuneCountInString(x.stdout) + utf8.RuneCountInString(x.stderr) +
		utf8.RuneCountInString(x.content)
}

func (t *transcript) displayText(text string, limit int) string {
	runes := []rune(terminalText(text))
	if len(runes) > limit {
		t.truncated = true
		return string(runes[:limit-1]) + "…"
	}
	return string(runes)
}

func (t *transcript) requestTool(call provider.ToolCall) {
	e := transcriptEntry{kind: entryTool, execution: &toolDisplay{
		id: call.ID, name: t.displayText(call.Name, 256), args: t.displayText(call.ArgumentsJSON, 16<<10),
		status: "requested", target: t.displayText(toolTarget(call), 2048),
	}}
	t.entries = append(t.entries, e)
	t.size += e.size()
	t.boundary = false
	t.trim()
}

func (t *transcript) updateTool(id string, update func(*toolDisplay)) bool {
	for i := len(t.entries) - 1; i >= 0; i-- {
		e := &t.entries[i]
		if e.execution == nil || e.execution.id != id || e.execution.complete {
			continue
		}
		old := e.size()
		update(e.execution)
		e.cache = nil
		t.size += e.size() - old
		t.trim()
		return true
	}
	return false
}

func (t *transcript) toolOutput(delta tool.OutputDelta) string {
	var activity string
	t.updateTool(delta.CallID, func(x *toolDisplay) {
		switch delta.Stream {
		case "stdout":
			x.stdout = t.displayText(x.stdout+delta.Text, 32<<10)
		case "stderr":
			x.stderr = t.displayText(x.stderr+delta.Text, 32<<10)
		default:
			return
		}
		x.status = "running"
		activity = x.name + " · " + delta.Stream + " · " + x.target
	})
	return activity
}

func (t *transcript) finishTool(id, status, content string) {
	if !t.updateTool(id, func(x *toolDisplay) {
		x.status, x.complete = status, true
		x.stdout, x.stderr, x.content = "", "", ""
		shell := tool.ShellResult{ExitCode: -1}
		// Shell outcomes use the native structured schema; denied/invalid
		// calls return ordinary diagnostic text instead.
		if x.name == "shell" && strings.HasPrefix(content, "{") && json.Unmarshal([]byte(content), &shell) == nil && (shell.ExitCode >= 0 || shell.Failure != "" || shell.TimedOut) {
			x.stdout = t.displayText(shell.Stdout, 32<<10)
			x.stderr = t.displayText(shell.Stderr, 32<<10)
			if shell.ExitCode >= 0 {
				x.status += fmt.Sprintf(" · exit %d", shell.ExitCode)
			}
			if shell.Failure != "" {
				x.status += " · " + string(shell.Failure)
			}
			if shell.Truncated {
				x.status += " · output truncated"
			}
			if shell.TimedOut {
				x.status += " · timed out"
			}
		} else {
			x.content = t.displayText(content, 64<<10)
		}
	}) {
		// The original request may have scrolled out of the bounded transcript.
		t.add(entryInfo, "Tool outcome ["+status+"]: "+t.displayText(content, 64<<10))
	}
}

func (t *transcript) interruptTools() {
	for i := range t.entries {
		e := &t.entries[i]
		if x := e.execution; x != nil && !x.complete {
			old := e.size()
			x.status, x.complete = "interrupted · final outcome unavailable", true
			e.cache = nil
			t.size += e.size() - old
		}
	}
	t.trim()
}

func (x *toolDisplay) render(verbose bool) string {
	text := "◆ " + x.name + " [" + x.status + "]"
	if x.target != "" {
		target := x.target
		if !verbose {
			target = compactOutput(target, false)
		}
		text += "\n  " + target
	}
	if verbose && x.args != "" {
		text += "\n" + x.args
	}
	for _, output := range []struct{ label, text string }{{"stdout", x.stdout}, {"stderr", x.stderr}, {"result", x.content}} {
		if output.text == "" {
			continue
		}
		preview := output.text
		if !verbose {
			preview = compactOutput(preview, !x.complete || output.label == "stderr")
		}
		text += "\n" + output.label + ": " + preview
	}
	return text
}

func toolTarget(call provider.ToolCall) string {
	var args struct {
		Command string `json:"command"`
		Path    string `json:"path"`
		Query   string `json:"query"`
	}
	if json.Unmarshal([]byte(call.ArgumentsJSON), &args) != nil {
		return "Arguments unavailable in preview (Ctrl+O)"
	}
	switch call.Name {
	case "shell":
		return args.Command
	case "search":
		return fmt.Sprintf("%q in %s", args.Query, args.Path)
	case "read", "write", "edit", "list":
		return args.Path
	}
	return ""
}

func compactOutput(text string, showTail bool) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > 4 {
		if showTail {
			lines = append([]string{"… earlier output (Ctrl+O)"}, lines[len(lines)-3:]...)
		} else {
			lines = append(lines[:3], "… more output (Ctrl+O)")
		}
	}
	for i, line := range lines {
		r := []rune(line)
		if len(r) > 200 {
			lines[i] = string(r[:199]) + "…"
		}
	}
	return strings.Join(lines, "\n")
}

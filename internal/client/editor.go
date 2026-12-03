package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

type editedDraft struct {
	text string
	err  error
}

func editDraft(ctx context.Context, root, draft string) tea.Cmd {
	editor := strings.TrimSpace(os.Getenv("VISUAL"))
	if editor == "" {
		editor = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if editor == "" {
		editor = "vi"
		if runtime.GOOS == "windows" {
			editor = "notepad.exe"
		}
	}
	return func() tea.Msg {
		path, err := exec.LookPath(editor)
		var args []string
		if err != nil {
			fields := strings.Fields(editor)
			path, err = exec.LookPath(fields[0])
			args = fields[1:]
		}
		if err != nil {
			return editedDraft{err: err}
		}
		f, err := os.CreateTemp("", "gocode-draft-*.md")
		if err != nil {
			return editedDraft{err: err}
		}
		name := f.Name()
		_, writeErr := f.WriteString(draft)
		if err := errors.Join(writeErr, f.Close()); err != nil {
			os.Remove(name)
			return editedDraft{err: err}
		}
		cmd := exec.CommandContext(ctx, path, append(args, name)...)
		cmd.Dir, cmd.Env = root, childEnvironment(os.Environ())
		return tea.ExecProcess(cmd, func(err error) tea.Msg {
			defer os.Remove(name)
			if err != nil {
				return editedDraft{err: err}
			}
			f, err := os.Open(name)
			if err != nil {
				return editedDraft{err: err}
			}
			defer f.Close()
			data, err := io.ReadAll(io.LimitReader(f, maxInputBytes+1))
			if err != nil {
				return editedDraft{err: err}
			}
			if len(data) > maxInputBytes || !utf8.Valid(data) {
				return editedDraft{err: fmt.Errorf("expected UTF-8 text up to %d KiB", maxInputBytes/1024)}
			}
			return editedDraft{text: terminalText(strings.ReplaceAll(string(data), "\r\n", "\n"))}
		})()
	}
}

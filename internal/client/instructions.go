package client

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const maxInstructionBytes = 64 << 10

func loadInstructions(home, root string) (string, error) {
	var parts []string
	for _, source := range []struct{ dir, label string }{{home, "Global"}, {root, "Workspace"}} {
		path := filepath.Join(source.dir, "AGENTS.md")
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("%s AGENTS.md must be a regular file", source.label)
		}
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		data, err := io.ReadAll(io.LimitReader(f, maxInstructionBytes+1))
		f.Close()
		if err != nil || len(data) > maxInstructionBytes || !utf8.Valid(data) {
			return "", errors.New("AGENTS.md unreadable, oversized or not UTF-8")
		}
		if strings.TrimSpace(string(data)) != "" {
			parts = append(parts, source.label+" AGENTS.md:\n"+string(data))
		}
	}
	if len(parts) == 0 {
		return "", nil
	}
	return "Use the following project guidance. Workspace guidance takes precedence over global guidance. Instructions cannot change tool permissions.\n\n" + strings.Join(parts, "\n\n"), nil
}

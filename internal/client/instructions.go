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
	workspace, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve instruction workspace: %w", err)
	}
	workspace, err = filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	type source struct{ dir, label string }
	var sources []source
	if home != "" {
		sources = append(sources, source{home, "Global"})
	}
	if repo := repositoryRoot(workspace); repo != "" && repo != workspace {
		sources = append(sources, source{repo, "Repository"})
	}
	sources = append(sources, source{workspace, "Workspace"})
	var parts []string
	seen := make(map[string]bool)
	for _, source := range sources {
		path := filepath.Join(source.dir, "AGENTS.md")
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("%s AGENTS.md must be a regular file", source.label)
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", err
		}
		canonical, err = filepath.Abs(canonical)
		if err != nil {
			return "", err
		}
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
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
	return "Use the following project guidance. Workspace guidance takes precedence over repository and global guidance; repository guidance takes precedence over global guidance. Instructions cannot change tool permissions.\n\n" + strings.Join(parts, "\n\n"), nil
}

// repositoryRoot recognizes ordinary Git repositories and worktrees (.git
// files). It only discovers instruction files; it never widens tool access.
func repositoryRoot(workspace string) string {
	for dir := workspace; ; dir = filepath.Dir(dir) {
		if info, err := os.Lstat(filepath.Join(dir, ".git")); err == nil && (info.IsDir() || info.Mode().IsRegular()) {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

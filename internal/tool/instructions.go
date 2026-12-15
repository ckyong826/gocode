package tool

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const maxInstructionBytes = 64 << 10

func LoadInstructions(home, root string) (string, error) {
	g, err := loadBaseGuidance(home, root)
	return g.text, err
}

type baseGuidance struct {
	text, version string
	present       bool
}

func loadBaseGuidance(home, root string) (baseGuidance, error) {
	workspace, err := filepath.EvalSymlinks(root)
	if err != nil {
		return baseGuidance{}, fmt.Errorf("resolve instruction workspace: %w", err)
	}
	workspace, err = filepath.Abs(workspace)
	if err != nil {
		return baseGuidance{}, err
	}
	type source struct{ dir, label string }
	var sources []source
	if home != "" {
		sources = append(sources, source{home, "Global"})
	}
	if repo := repositoryRoot(workspace); repo != "" && !samePath(repo, workspace) {
		sources = append(sources, source{repo, "Repository"})
		rel, err := filepath.Rel(repo, workspace)
		if err != nil {
			return baseGuidance{}, err
		}
		components := strings.Split(rel, string(filepath.Separator))
		if len(components) >= maxScopedInstructionDepth {
			return baseGuidance{}, errors.New("instruction ancestor depth limit")
		}
		dir := repo
		for _, component := range components[:len(components)-1] {
			dir = filepath.Join(dir, component)
			label, err := filepath.Rel(repo, dir)
			if err != nil {
				return baseGuidance{}, err
			}
			sources = append(sources, source{dir, "Ancestor " + filepath.ToSlash(label)})
		}
	}
	sources = append(sources, source{workspace, "Workspace"})
	var parts []string
	hash := sha256.New()
	present := false
	seen := make(map[string]bool)
	for _, source := range sources {
		path := filepath.Join(source.dir, "AGENTS.md")
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			fmt.Fprintf(hash, "%s:%q:absent\n", source.label, path)
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return baseGuidance{}, fmt.Errorf("%s AGENTS.md must be a regular file", source.label)
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			return baseGuidance{}, err
		}
		canonical, err = filepath.Abs(canonical)
		if err != nil {
			return baseGuidance{}, err
		}
		if seen[canonical] {
			continue
		}
		present = true
		seen[canonical] = true
		f, err := os.Open(path)
		if err != nil {
			return baseGuidance{}, err
		}
		actual, statErr := f.Stat()
		if statErr != nil || !actual.Mode().IsRegular() || !os.SameFile(info, actual) {
			f.Close()
			return baseGuidance{}, errors.New("AGENTS.md changed while opening")
		}
		data, err := io.ReadAll(io.LimitReader(f, maxInstructionBytes+1))
		f.Close()
		if err != nil || len(data) > maxInstructionBytes || !utf8.Valid(data) {
			return baseGuidance{}, errors.New("AGENTS.md unreadable, oversized or not UTF-8")
		}
		fmt.Fprintf(hash, "%s:%q:%x\n", source.label, canonical, sha256.Sum256(data))
		if strings.TrimSpace(string(data)) != "" {
			parts = append(parts, source.label+" AGENTS.md:\n"+string(data))
		}
	}
	g := baseGuidance{version: hex.EncodeToString(hash.Sum(nil)), present: present}
	if len(parts) > 0 {
		g.text = "Use the following project guidance. Workspace guidance takes precedence over repository and global guidance; repository guidance takes precedence over global guidance. Within the repository, more specific ancestor guidance overrides less specific guidance. Instructions cannot change tool permissions.\n\n" + strings.Join(parts, "\n\n")
	}
	if len(g.text) > maxInstructionBytes {
		return baseGuidance{}, errors.New("combined AGENTS.md guidance exceeds limit")
	}
	return g, nil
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

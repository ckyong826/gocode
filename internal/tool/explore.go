package tool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxExploreEntries = 2000
const maxSearchFiles = 200
const maxSearchMatches = 100
const maxSearchDepth = 16
const maxSearchBytes = 16 << 20

func directoryArg(a Arguments) (string, error) {
	path, err := a.RequiredString("path")
	if err != nil {
		return "", err
	}
	if path != "." && !validPath(path) {
		return "", fmt.Errorf("%w: expected workspace-relative directory or .", ErrInvalidArguments)
	}
	return path, nil
}

// Directory reads share the native workspace boundary and never launch a
// shell. Bound work even in huge directories; do not follow symlinks/junctions.
func (w workspace) entries(ctx context.Context, name string, limit int) ([]os.DirEntry, bool, error) {
	path, expected, err := w.resolvePath(name, false, true)
	if err != nil {
		return nil, false, err
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, errWorkspace
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !actual.IsDir() || !os.SameFile(expected, actual) {
		return nil, false, errWorkspace
	}
	entries, err := f.ReadDir(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	truncated := len(entries) > limit
	entries = entries[:min(limit, len(entries))]
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, truncated, ctx.Err()
}

func (w workspace) prepareList(a Arguments) (Operation, error) {
	if err := a.CheckFields("path"); err != nil {
		return nil, err
	}
	path, err := directoryArg(a)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (Outcome, error) {
		entries, truncated, err := w.entries(ctx, path, maxExploreEntries)
		if err != nil {
			return Outcome{}, err
		}
		var out strings.Builder
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return Outcome{}, err
			}
			label := entry.Name()
			kind := "file"
			switch {
			case entry.Type()&os.ModeSymlink != 0:
				kind = "link (not followed)"
			case entry.IsDir():
				kind = "directory"
			case !entry.Type().IsRegular():
				kind = "special (not read)"
			}
			line := fmt.Sprintf("%s %q\n", kind, label)
			if out.Len()+len(line) > maxReadBytes-128 {
				truncated = true
				break
			}
			out.WriteString(line)
		}
		if truncated {
			out.WriteString("[listing truncated]\n")
		}
		return success(out.String()), nil
	}, nil
}

func (w workspace) prepareSearch(a Arguments) (Operation, error) {
	if err := a.CheckFields("path", "query"); err != nil {
		return nil, err
	}
	path, err := directoryArg(a)
	if err != nil {
		return nil, err
	}
	query, err := a.RequiredString("query")
	if err != nil || len(query) > 1024 || strings.ContainsAny(query, "\r\n\x00") {
		return nil, fmt.Errorf("%w: query must be a single-line literal of at most 1024 bytes", ErrInvalidArguments)
	}
	return func(ctx context.Context) (Outcome, error) {
		var out strings.Builder
		files, matches, entriesLeft := 0, 0, maxExploreEntries
		bytesRead := 0
		truncated := false
		var walk func(string, int) error
		walk = func(dir string, depth int) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if depth > maxSearchDepth || entriesLeft <= 0 || files >= maxSearchFiles || bytesRead >= maxSearchBytes || matches >= maxSearchMatches {
				truncated = true
				return nil
			}
			entries, partial, err := w.entries(ctx, dir, entriesLeft)
			if err != nil {
				return err
			}
			truncated = truncated || partial
			entriesLeft -= len(entries)
			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				if files >= maxSearchFiles || bytesRead >= maxSearchBytes || matches >= maxSearchMatches || out.Len() >= maxReadBytes-128 {
					truncated = true
					break
				}
				if strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" || entry.Type()&os.ModeSymlink != 0 {
					continue
				}
				rel := filepath.ToSlash(filepath.Join(dir, entry.Name()))
				if !validPath(rel) {
					continue
				}
				if entry.IsDir() {
					if err := walk(rel, depth+1); err != nil {
						if ctx.Err() != nil {
							return ctx.Err()
						}
						truncated = true
					}
					continue
				}
				if !entry.Type().IsRegular() {
					continue
				}
				files++
				content, consumed, err := w.readBounded(ctx, rel, maxSearchBytes-bytesRead)
				bytesRead += consumed
				if err != nil {
					truncated = true
					continue
				}
				if !strings.Contains(content, query) {
					continue
				}
				rest := content
				for lineNum := 1; len(rest) > 0; lineNum++ {
					if err := ctx.Err(); err != nil {
						return err
					}
					var line string
					nl := strings.IndexByte(rest, '\n')
					if nl < 0 {
						line = rest
						rest = ""
					} else {
						line = rest[:nl]
						rest = rest[nl+1:]
					}
					index := strings.Index(line, query)
					if index < 0 {
						continue
					}
					if matches >= maxSearchMatches {
						truncated = true
						break
					}
					line = matchExcerpt(line, query, index)
					result := fmt.Sprintf("%s:%d: %s\n", rel, lineNum, line)
					if out.Len()+len(result) > maxReadBytes-128 {
						truncated = true
						break
					}
					out.WriteString(result)
					matches++
				}
			}
			return nil
		}
		if err := walk(path, 0); err != nil {
			return Outcome{}, err
		}
		if matches == 0 {
			out.WriteString("No matches in searched text files.\n")
		}
		if truncated {
			out.WriteString("[search truncated; narrow directory or query]\n")
		}
		return success(out.String()), nil
	}, nil
}

// Keep the complete first match visible, with bounded surrounding context.
func matchExcerpt(line, query string, index int) string {
	const excerptRunes = 256
	if len(line) <= excerptRunes {
		return line
	}
	runes := []rune(line)
	first := utf8.RuneCountInString(line[:index])
	match := utf8.RuneCountInString(query)
	width := max(excerptRunes, match)
	if len(runes) <= width {
		return line
	}
	start := max(0, min(first-(width-match)/2, len(runes)-width))
	end := start + width
	result := string(runes[start:end])
	if start > 0 {
		result = "…" + result
	}
	if end < len(runes) {
		result += "…"
	}
	return result
}

// MentionPaths lists selectable paths without opening file contents.
func MentionPaths(ctx context.Context, root, dir string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w, err := newWorkspace(root)
	if err != nil {
		return nil, err
	}
	entries, _, err := w.entries(ctx, dir, maxExploreEntries)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := filepath.ToSlash(filepath.Join(dir, e.Name()))
		if !validPath(name) || e.Type()&os.ModeSymlink != 0 || !(e.IsDir() || e.Type().IsRegular()) {
			continue
		}
		if _, _, err := w.resolvePath(name, false, e.IsDir()); err != nil {
			continue
		}
		if e.IsDir() {
			name += "/"
		}
		paths = append(paths, name)
	}
	return paths, nil
}

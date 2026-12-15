package client

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/ckyong826/gocode/internal/tool"
)

const mentionCacheTTL = 2 * time.Second
const maxMentionCacheEntries = 32

type mentionCacheEntry struct {
	paths   []string
	fetched time.Time
}

type mentionState struct {
	dir         string
	seq         uint64
	cancel      context.CancelFunc
	paths       []string
	cachedText  string
	cachedItems []completion
	cache       map[string]mentionCacheEntry
}

type mentionResult struct {
	seq   uint64
	key   string
	paths []string
	err   error
}

func mentionToken(text string) (prefix, dir, query string) {
	at := -1
	wordStart, quoted := true, false
	for i, r := range text {
		if quoted {
			if r == '"' || r == '\n' {
				at, quoted = -1, false
			}
		} else if unicode.IsSpace(r) {
			at = -1
		} else if wordStart && r == '@' {
			at = i
		} else if at >= 0 && i == at+1 && r == '"' {
			quoted = true
		}
		wordStart = unicode.IsSpace(r)
	}
	if at < 0 {
		return
	}
	token := strings.TrimPrefix(text[at+1:], "\"")
	i := strings.LastIndexByte(token, '/')
	dir = "."
	if i >= 0 {
		dir = token[:i]
		if dir == "" {
			return "", "", ""
		}
	}
	return text[:at], dir, token[i+1:]
}

func (m *terminalModel) refreshMentions() tea.Cmd {
	return m.refreshMentionPaths(false)
}

func (m *terminalModel) refreshMentionPaths(workspaceChanged bool) tea.Cmd {
	if workspaceChanged {
		m.mentions.cache = nil
	}
	var dir string
	if m.cfg.cwd != "" && !m.menuDismissed && m.cursor == len(m.input) && m.picker == nil && m.approval == nil && m.io == nil && m.historySearch == nil {
		_, dir, _ = mentionToken(string(m.input))
	}
	if dir == m.mentions.dir && (!workspaceChanged || dir == "") {
		return nil
	}
	if m.mentions.cancel != nil {
		m.mentions.cancel()
	}
	cache := m.mentions.cache
	m.mentions = mentionState{dir: dir, seq: m.mentions.seq + 1, cache: cache}
	if dir == "" {
		return nil
	}
	key := m.cfg.cwd + "\x00" + dir
	if !workspaceChanged && cache != nil {
		if entry, ok := cache[key]; ok && time.Since(entry.fetched) < mentionCacheTTL {
			m.mentions.paths = entry.paths
			return nil
		}
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.mentions.cancel = cancel
	root, seq := m.cfg.cwd, m.mentions.seq
	return func() tea.Msg {
		defer cancel()
		paths, err := tool.MentionPaths(ctx, root, dir)
		return mentionResult{seq: seq, key: key, paths: paths, err: err}
	}
}

func (m *terminalModel) mentionSuggestions(text string) []completion {
	if text == m.mentions.cachedText {
		return m.mentions.cachedItems
	}
	prefix, dir, query := mentionToken(text)
	if dir == "" || dir != m.mentions.dir {
		return nil
	}
	query = strings.ToLower(query)
	var items []completion
	for _, path := range m.mentions.paths {
		base := strings.TrimSuffix(path, "/")
		base = base[strings.LastIndexByte(base, '/')+1:]
		remaining := strings.ToLower(base)
		match := true
		for _, r := range query {
			i := strings.IndexRune(remaining, r)
			if i < 0 {
				match = false
				break
			}
			remaining = remaining[i+utf8.RuneLen(r):]
		}
		if !match || terminalText(path) != path || strings.IndexFunc(path, unicode.IsControl) >= 0 {
			continue
		}
		value, kind := "@"+path, "directory"
		if strings.IndexFunc(path, unicode.IsSpace) >= 0 {
			value = "@\"" + path
			if !strings.HasSuffix(path, "/") {
				value += "\""
			}
		}
		if !strings.HasSuffix(path, "/") {
			kind = "file"
			value += " "
		}
		if len(prefix)+len(value) > maxInputBytes {
			continue
		}
		items = append(items, completion{path, prefix + value, kind})
		if len(items) == 32 {
			break
		}
	}
	m.mentions.cachedText, m.mentions.cachedItems = text, items
	return items
}

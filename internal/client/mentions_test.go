package client

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestMentionRefreshAfterWorkspaceChange(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "old.txt")
	if err := os.WriteFile(old, nil, 0600); err != nil {
		t.Fatal(err)
	}
	m := &terminalModel{ctx: context.Background(), cfg: config{cwd: root}, input: []rune("@"), cursor: 1}
	first := m.refreshMentions()
	if first == nil {
		t.Fatal("initial mention lookup not scheduled")
	}
	m.Update(first())
	if got := m.mentionSuggestions("@"); len(got) != 1 || got[0].label != "old.txt" {
		t.Fatalf("initial suggestions: %+v", got)
	}
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "new.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if m.refreshMentions() != nil {
		t.Fatal("ordinary typing should reuse directory cache")
	}
	refresh := m.refreshMentionPaths(true)
	if refresh == nil {
		t.Fatal("workspace change did not refresh current directory")
	}
	m.Update(refresh())
	if got := m.mentionSuggestions("@"); len(got) != 1 || got[0].label != "new.txt" {
		t.Fatalf("updated suggestions: %+v", got)
	}
}

func TestMentionCacheRejectsStaleAndErroredResults(t *testing.T) {
	m := &terminalModel{ctx: context.Background(), cfg: config{cwd: t.TempDir()}}
	m.mentions.seq = 2
	m.Update(mentionResult{seq: 1, key: "stale", paths: []string{"x"}})
	m.Update(mentionResult{seq: 2, key: "failed", err: context.Canceled})
	if len(m.mentions.cache) != 0 {
		t.Fatalf("stale or errored result cached: %v", m.mentions.cache)
	}
	m.Update(mentionResult{seq: 2, key: "ok", paths: []string{"a"}})
	if _, ok := m.mentions.cache["ok"]; !ok {
		t.Fatal("current successful result not cached")
	}
}

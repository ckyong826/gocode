package client

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
)

func completedTurn(prompt, response string) []provider.Message {
	return []provider.Message{provider.UserMessage(prompt), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: response}}}}
}

func TestC012_SessionResumeAndInterruptedTail(t *testing.T) {
	dir, root := t.TempDir(), t.TempDir()
	s, err := createSession(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	id := s.id
	if err := s.begin("hello"); err != nil {
		t.Fatal(err)
	}
	if err := s.complete(completedTurn("hello", "world"), provider.Usage{Known: true, InputTokens: 12, OutputTokens: 4}); err != nil {
		t.Fatal(err)
	}
	if err := s.begin("interrupted"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"kind":`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	s, err = resumeSession(dir, root, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(s.history) != 2 || !s.interrupted || s.history[1].Content[0].Text != "world" {
		t.Fatal("resume lost complete history or interruption")
	}
	if err := s.begin("next"); err != nil {
		t.Fatal(err)
	}
	if err := s.complete(append(append([]provider.Message(nil), s.history...), completedTurn("next", "ok")...), provider.Usage{}); err != nil {
		t.Fatal(err)
	}
	if len(s.history) != 4 {
		t.Fatal("continuation not committed")
	}
}

func TestC013_SessionRejectsInvalidAndConcurrentResume(t *testing.T) {
	dir, root := t.TempDir(), t.TempDir()
	s, err := createSession(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	id := s.id
	if _, err := resumeSession(dir, root, id); err == nil {
		t.Fatal("concurrent session opened")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := resumeSession(dir, t.TempDir(), id); err == nil {
		t.Fatal("different workspace accepted")
	}
	if _, err := resumeSession(dir, root, "../outside"); err == nil {
		t.Fatal("unsafe session ID accepted")
	}
	f, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("not json\n")
	f.Close()
	if _, err := resumeSession(dir, root, id); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("corrupt record not reported: %v", err)
	}
}

func TestC014_InstructionPrecedence(t *testing.T) {
	global, root := t.TempDir(), t.TempDir()
	for _, item := range []struct{ path, text string }{
		{filepath.Join(global, "AGENTS.md"), "global guidance"},
		{filepath.Join(root, "AGENTS.md"), "project guidance"},
	} {
		if err := os.WriteFile(item.path, []byte(item.text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := loadInstructions(global, root)
	if err != nil || !strings.Contains(got, "global guidance") || !strings.Contains(got, "project guidance") ||
		strings.Index(got, "Global AGENTS.md:") >= strings.Index(got, "Workspace AGENTS.md:") {
		t.Fatalf("instruction order: %q %v", got, err)
	}
}

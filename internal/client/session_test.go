package client

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
)

func completedTurn(prompt, response string) []provider.Message {
	return []provider.Message{provider.UserMessage(prompt), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: response}}}}
}

func TestC012_SessionResumeAndInterruptedTail(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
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
	dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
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

func TestC023_StrictSessionRecord(t *testing.T) {
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	prefix := `{"version":1,"time":"` + stamp + `",`
	for _, body := range []string{
		`"kind":"begin","prompt":"x","Prompt":"y"}`,
		`"kind":"abort","prompt":"unexpected"}`,
		`"kind":"abort","unknown":true}`,
		`"kind":"complete","messages":[{"Role":"user","Content":[{"Kind":"text","Text":"x"}]}],"usage":{"Known":true,"InputTokens":-1}}`,
	} {
		if _, err := decodeSessionRecord([]byte(prefix + body)); err == nil {
			t.Fatalf("invalid record accepted: %s", body)
		}
	}
}

func TestC024_ExistingSessionPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
	s, err := createSession(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	id := s.id
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, id+".jsonl"), 0644); err != nil {
		t.Fatal(err)
	}
	if reopened, err := resumeSession(dir, root, id); err == nil {
		reopened.Close()
		t.Fatal("non-private history reopened")
	}
}

func TestC025_HistoryRejectsInactivePayload(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
	s, err := createSession(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.begin("x"); err != nil {
		t.Fatal(err)
	}
	history := completedTurn("x", "answer")
	history[1].Content[0].Call = provider.ToolCall{ID: "hidden", Name: "shell"}
	if err := s.complete(history, provider.Usage{}); err == nil {
		t.Fatal("inactive call payload accepted")
	}
	if len(s.history) != 0 {
		t.Fatal("invalid history committed")
	}
}

func TestC026_RepositoryRootInstructionDiscovery(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	workspace := filepath.Join(repo, "src")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(repo, ".git"):           "gitdir: fake-worktree",
		filepath.Join(home, "AGENTS.md"):      "global-rules",
		filepath.Join(repo, "AGENTS.md"):      "repo-rules",
		filepath.Join(workspace, "AGENTS.md"): "workspace-rules",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := loadInstructions(home, workspace)
	global, repository, local := strings.Index(got, "Global AGENTS.md:"), strings.Index(got, "Repository AGENTS.md:"), strings.Index(got, "Workspace AGENTS.md:")
	if err != nil || global < 0 || repository <= global || local <= repository || !strings.Contains(got, "repo-rules") {
		t.Fatalf("incorrect instruction discovery: %q %v", got, err)
	}
}

type failingSessionFile struct {
	sessionFile
	failWrite bool
	failSync  bool
}

func (f *failingSessionFile) Write(data []byte) (int, error) {
	if f.failWrite {
		f.failWrite = false
		n, _ := f.sessionFile.Write(data[:len(data)/2])
		return n, errors.New("injected write failure")
	}
	return f.sessionFile.Write(data)
}

func (f *failingSessionFile) Sync() error {
	if f.failSync {
		f.failSync = false
		return errors.New("injected sync failure")
	}
	return f.sessionFile.Sync()
}

func TestC027_CompletionPersistenceFailure(t *testing.T) {
	for _, fault := range []string{"write", "sync", "size"} {
		t.Run(fault, func(t *testing.T) {
			dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
			s, err := createSession(dir, root)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.begin("first"); err != nil {
				t.Fatal(err)
			}
			first := completedTurn("first", "durable")
			if err := s.complete(first, provider.Usage{}); err != nil {
				t.Fatal(err)
			}
			if err := s.begin("second"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "effect.txt"), []byte("changed"), 0600); err != nil {
				t.Fatal(err)
			}
			answer := "not durable"
			switch fault {
			case "write", "sync":
				s.file = &failingSessionFile{sessionFile: s.file, failWrite: fault == "write", failSync: fault == "sync"}
			case "size":
				answer = strings.Repeat("x", maxSessionBytes)
			}
			history := append(append([]provider.Message(nil), first...), completedTurn("second", answer)...)
			err = finishSessionRun(s, runResult{Status: agent.RunCompleted, Conversation: agent.ConversationResult{Messages: history}})
			if err == nil || !strings.Contains(err.Error(), "agent completed") || !equalHistory(s.history, first) {
				t.Fatalf("incorrect persistence outcome: %v", err)
			}
			id := s.id
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			restored, err := resumeSession(dir, root, id)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			if !restored.interrupted || !equalHistory(restored.history, first) {
				t.Fatal("failed turn was restored as durable")
			}
			if data, err := os.ReadFile(filepath.Join(root, "effect.txt")); err != nil || string(data) != "changed" {
				t.Fatal("unexpected side-effect rollback")
			}
		})
	}
}

package session

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/provider"
)

func completedTurn(prompt, response string) []provider.Message {
	return []provider.Message{provider.UserMessage(prompt), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: response}}}}
}

func TestC012_SessionResumeAndInterruptedTail(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
	s, err := Create(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	id := s.id
	if err := s.Begin("hello"); err != nil {
		t.Fatal(err)
	}
	if err := s.Complete(completedTurn("hello", "world"), provider.Usage{Known: true, InputTokens: 12, OutputTokens: 4}); err != nil {
		t.Fatal(err)
	}
	if err := s.Begin("interrupted"); err != nil {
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
	s, err = Resume(dir, root, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(s.history) != 2 || !s.interrupted || s.history[1].Content[0].Text != "world" {
		t.Fatal("resume lost complete history or interruption")
	}
	if err := s.Begin("next"); err != nil {
		t.Fatal(err)
	}
	if err := s.Complete(append(append([]provider.Message(nil), s.history...), completedTurn("next", "ok")...), provider.Usage{}); err != nil {
		t.Fatal(err)
	}
	if len(s.history) != 4 {
		t.Fatal("continuation not committed")
	}
}

func TestC013_SessionRejectsInvalidAndConcurrentResume(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
	s, err := Create(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	id := s.id
	if _, err := Resume(dir, root, id); err == nil {
		t.Fatal("concurrent session opened")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Resume(dir, t.TempDir(), id); err == nil {
		t.Fatal("different workspace accepted")
	}
	if _, err := Resume(dir, root, "../outside"); err == nil {
		t.Fatal("unsafe session ID accepted")
	}
	f, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("not json\n")
	f.Close()
	if _, err := Resume(dir, root, id); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("corrupt record not reported: %v", err)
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
	s, err := Create(dir, root)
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
	if reopened, err := Resume(dir, root, id); err == nil {
		reopened.Close()
		t.Fatal("non-private history reopened")
	}
}

func TestC025_HistoryRejectsInactivePayload(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
	s, err := Create(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Begin("x"); err != nil {
		t.Fatal(err)
	}
	history := completedTurn("x", "answer")
	history[1].Content[0].Call = provider.ToolCall{ID: "hidden", Name: "shell"}
	if err := s.Complete(history, provider.Usage{}); err == nil {
		t.Fatal("inactive call payload accepted")
	}
	if len(s.history) != 0 {
		t.Fatal("invalid history committed")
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
			s, err := Create(dir, root)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.Begin("first"); err != nil {
				t.Fatal(err)
			}
			first := completedTurn("first", "durable")
			if err := s.Complete(first, provider.Usage{}); err != nil {
				t.Fatal(err)
			}
			if err := s.Begin("second"); err != nil {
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
			err = s.Complete(history, provider.Usage{})
			if err == nil || !equalHistory(s.history, first) {
				t.Fatalf("incorrect persistence outcome: %v", err)
			}
			_ = s.Abort() // A failed completion must never be published as durable.
			id := s.id
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			restored, err := Resume(dir, root, id)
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

func TestHistorySnapshotDoesNotAliasStorage(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
	s, err := Create(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Begin("x"); err != nil {
		t.Fatal(err)
	}
	history := completedTurn("x", "answer")
	if err := s.Complete(history, provider.Usage{}); err != nil {
		t.Fatal(err)
	}
	history[1].Content[0].Text = "caller mutation"
	snapshot := s.History()
	snapshot[0].Content[0].Text = "snapshot mutation"
	snapshot[1] = provider.Message{}
	got := s.History()
	if !equalHistory(got, completedTurn("x", "answer")) {
		t.Fatal("caller mutated durable history through an alias")
	}
}

func TestDiscardNewRequiresProvisionalOwnership(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
	fresh, err := Create(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	id := fresh.ID()
	if err := fresh.DiscardNew(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, id+".jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("provisional log remains: %v", err)
	}
	for _, mode := range []string{"resumed", "aborted"} {
		t.Run(mode, func(t *testing.T) {
			s, err := Create(dir, root)
			if err != nil {
				t.Fatal(err)
			}
			id := s.ID()
			defer s.Close()
			if mode == "resumed" {
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				s, err = Resume(dir, root, id)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
			} else {
				if err := s.Begin("accepted"); err != nil {
					t.Fatal(err)
				}
				if err := s.Abort(); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.DiscardNew(); err == nil {
				t.Fatal("discarded non-provisional session")
			}
			if _, err := os.Stat(filepath.Join(dir, id+".jsonl")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSaveNameRejectsUnsafeMetadata(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "sessions")
	s, err := Create(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := SaveName(dir, "../outside", "name"); err == nil {
		t.Fatal("accepted unsafe session ID")
	}
	if _, err := os.Stat(filepath.Join(parent, "outside.name")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected path outside sessions: %v", err)
	}
	for _, name := range []string{"", "multi\nline", strings.Repeat("x", 257), string([]byte{0xff})} {
		if err := SaveName(dir, s.ID(), name); err == nil {
			t.Fatal("accepted invalid session name")
		}
	}
	if err := SaveName(dir, s.ID(), "safe name"); err != nil {
		t.Fatal(err)
	}
	if got := loadSessionName(dir, s.ID(), func(s string) string { return s }); got != "safe name" {
		t.Fatalf("session name = %q", got)
	}
}

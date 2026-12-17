package client

import (
	"github.com/ckyong826/gocode/internal/tool"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	sessionstore "github.com/ckyong826/gocode/internal/session"
)

func completedTurn(prompt, response string) []provider.Message {
	return []provider.Message{provider.UserMessage(prompt), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: response}}}}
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
	got, err := tool.LoadInstructions(global, root)
	if err != nil || !strings.Contains(got, "global guidance") || !strings.Contains(got, "project guidance") ||
		strings.Index(got, "Global AGENTS.md:") >= strings.Index(got, "Workspace AGENTS.md:") {
		t.Fatalf("instruction order: %q %v", got, err)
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
	got, err := tool.LoadInstructions(home, workspace)
	global, repository, local := strings.Index(got, "Global AGENTS.md:"), strings.Index(got, "Repository AGENTS.md:"), strings.Index(got, "Workspace AGENTS.md:")
	if err != nil || global < 0 || repository <= global || local <= repository || !strings.Contains(got, "repo-rules") {
		t.Fatalf("incorrect instruction discovery: %q %v", got, err)
	}
}

// Keep an integration check at the client boundary: a successful model run
// whose history cannot be saved must be reported as a persistence failure.
func TestC027_ClientReportsCompletionPersistenceFailure(t *testing.T) {
	dir, root := filepath.Join(t.TempDir(), "sessions"), t.TempDir()
	s, err := sessionstore.Create(dir, root)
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
	history := append(s.History(), completedTurn("second", strings.Repeat("x", 32<<20))...)
	err = finishSessionRun(s, runResult{Status: agent.RunCompleted, Conversation: agent.ConversationResult{Messages: history}})
	if err == nil || !strings.Contains(err.Error(), "agent completed") || len(s.History()) != len(first) {
		t.Fatalf("incorrect client persistence outcome: %v", err)
	}
}

package client

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	sessionstore "github.com/ckyong826/gocode/internal/session"
	"github.com/ckyong826/gocode/internal/session/journal"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestSlashCompactAndContextDiagnostics(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	dir := filepath.Join(home, "sessions")

	s, err := sessionstore.Create(dir, cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Begin("Initial prompt"); err != nil {
		t.Fatal(err)
	}
	history := []provider.Message{
		provider.UserMessage("Initial prompt"),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("verbose answer text ", 80)}}},
	}
	if err := s.Complete(history, provider.Usage{Known: true, InputTokens: 200, OutputTokens: 100}); err != nil {
		t.Fatal(err)
	}

	cfg := config{home: home, cwd: cwd, mode: tool.ModeReadOnly, dialect: "openai", model: "test-model"}
	p := &scripted.Provider{Events: []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "Compact summary focusing on tests."},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop, Usage: provider.Usage{Known: true, InputTokens: 50, OutputTokens: 15}},
	}}

	// Run /compact with focus.
	compactMsg, compactDiag, err := runManualCompact(context.Background(), cfg, p, s, "focus on tests")
	if err != nil {
		t.Fatalf("runManualCompact failed: %v", err)
	}
	if !strings.Contains(compactMsg, "Compaction completed") || compactDiag.Stats.Completed != 1 || compactDiag.Stats.Scheduled != 1 {
		t.Fatalf("unexpected compact output=%q diag=%+v", compactMsg, compactDiag)
	}

	// Run /context and verify reduction diagnostics include floor, reserve/headroom, counts, and reason.
	ctxMsg, ctxDiag, err := inspectSessionContext(cfg, p, s)
	if err != nil {
		t.Fatalf("inspectSessionContext failed: %v", err)
	}
	for _, want := range []string{
		"Context diagnostics:",
		"Mandatory floor (F):",
		"Reserve/headroom (H):",
		"scheduled=1 completed=1 no_benefit=0 failed=0 cancelled=0",
		"Last episode:",
	} {
		if !strings.Contains(ctxMsg, want) {
			t.Fatalf("/context missing %q in:\n%s", want, ctxMsg)
		}
	}
	if ctxDiag.Headroom <= 0 || ctxDiag.Floor <= 0 {
		t.Fatalf("expected positive floor and headroom, got %+v", ctxDiag)
	}

	// Verify /compact blocks safely when an uncertain operation exists in the agent journal.
	j, err := journal.Open(agentJournalPath(dir, s.ID()))
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Append(journal.Record{
		FormatVersion: 2, RecordID: "u-i", SessionID: s.ID(), TaskID: "t", AgentID: s.ID() + ":main",
		OperationID: "op-u", Kind: journal.KindIntent, Intent: &journal.Intent{Tool: "shell"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(journal.Record{
		FormatVersion: 2, RecordID: "u-s", SessionID: s.ID(), TaskID: "t", AgentID: s.ID() + ":main",
		OperationID: "op-u", Kind: journal.KindStart, Start: &journal.Start{Tool: "shell"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runManualCompact(context.Background(), cfg, p, s, ""); err == nil || !strings.Contains(err.Error(), "uncertain effects") {
		t.Fatalf("expected uncertain operations block on /compact, got %v", err)
	}
}

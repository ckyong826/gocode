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

type capProvider struct {
	scripted.Provider
	caps provider.Capabilities
}

func (p *capProvider) Capabilities() provider.Capabilities { return p.caps }

func TestSlashTasksResumeDiagnosticsAndSafeModelSwitch(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	dir := filepath.Join(home, "sessions")

	s, err := sessionstore.Create(dir, cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Begin("Build task continuity"); err != nil {
		t.Fatal(err)
	}
	history := []provider.Message{
		provider.UserMessage("Build task continuity"),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
			{Kind: provider.ContentReasoning, Text: "private thinking"},
			{Kind: provider.ContentText, Text: "Working on it."},
		}},
	}
	if err := s.Complete(history, provider.Usage{Known: true, InputTokens: 100, OutputTokens: 40}); err != nil {
		t.Fatal(err)
	}

	cfg := config{home: home, cwd: cwd, mode: tool.ModeReadOnly, dialect: "deepseek", model: "deepseek-reasoner"}
	p := &capProvider{caps: provider.Capabilities{Dialect: "deepseek", Model: "deepseek-reasoner", Window: 64000, Generation: 4096}}

	// 1. /tasks create, show, archive, reopen, list.
	createdOut, err := runTasksCommand(cfg, p, s, "create Finish Phase 2A.3 continuity")
	if err != nil || !strings.Contains(createdOut, "Created persistent task") {
		t.Fatalf("/tasks create failed: out=%q err=%v", createdOut, err)
	}
	// Extract task ID.
	fields := strings.Fields(createdOut)
	var taskID string
	for i, f := range fields {
		if f == "task" && i+1 < len(fields) {
			taskID = fields[i+1]
			break
		}
	}
	if taskID == "" {
		t.Fatalf("could not parse task ID from %q", createdOut)
	}
	showOut, err := runTasksCommand(cfg, p, s, "show "+taskID)
	if err != nil || !strings.Contains(showOut, "Finish Phase 2A.3 continuity") || !strings.Contains(showOut, "Verification:") {
		t.Fatalf("/tasks show failed: out=%q err=%v", showOut, err)
	}
	archOut, err := runTasksCommand(cfg, p, s, "archive "+taskID)
	if err != nil || !strings.Contains(archOut, "Archived task") {
		t.Fatalf("/tasks archive failed: out=%q err=%v", archOut, err)
	}
	reopenOut, err := runTasksCommand(cfg, p, s, "reopen "+taskID)
	if err != nil || !strings.Contains(reopenOut, "Reopened task") {
		t.Fatalf("/tasks reopen failed: out=%q err=%v", reopenOut, err)
	}

	// Add an uncertain operation to verify /tasks and /context report unknown-operation & resume diagnostics!
	j, err := journal.Open(agentJournalPath(dir, s.ID()))
	if err != nil {
		t.Fatal(err)
	}
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "ui", SessionID: s.ID(), TaskID: s.ID() + "-session", AgentID: s.ID() + ":main",
		OperationID: "op-resume-check", Kind: journal.KindIntent, Intent: &journal.Intent{Tool: "shell", Target: "deploy"},
	})
	_ = j.Append(journal.Record{
		FormatVersion: 2, RecordID: "us", SessionID: s.ID(), TaskID: s.ID() + "-session", AgentID: s.ID() + ":main",
		OperationID: "op-resume-check", Kind: journal.KindStart, Start: &journal.Start{Tool: "shell", Target: "deploy"},
	})
	_ = j.Close()

	listOut, err := runTasksCommand(cfg, p, s, "")
	if err != nil || !strings.Contains(listOut, taskID) || !strings.Contains(listOut, "unknown_start=1") || !strings.Contains(listOut, "Fresh approval required") {
		t.Fatalf("/tasks list missing task/resume diagnostics:\n%s\nerr=%v", listOut, err)
	}
	ctxOut, _, err := inspectSessionContext(cfg, p, s)
	if err != nil || !strings.Contains(ctxOut, "Resume & task diagnostics:") || !strings.Contains(ctxOut, "unknown_start=1") {
		t.Fatalf("/context missing resume diagnostics:\n%s\nerr=%v", ctxOut, err)
	}

	// 2. Portable model switch succeeds to compatible OpenAI model and rejects tiny incompatible window!
	destCfg := cfg
	destCfg.dialect = "openai"
	destCfg.model = "gpt-5"
	destP := &capProvider{caps: provider.Capabilities{Dialect: "openai", Model: "gpt-5", Window: 128000, Generation: 8000}}
	rep, err := switchSessionModel(context.Background(), cfg, p, destCfg, destP, s)
	if err != nil || rep == nil || rep.StrippedOpaqueBlocks != 1 || rep.PreservedOriginals != 1 {
		t.Fatalf("switchSessionModel failed: rep=%+v err=%v", rep, err)
	}
	tinyP := &capProvider{caps: provider.Capabilities{Dialect: "openai", Model: "tiny", Window: 350, Generation: 50}}
	if _, err := switchSessionModel(context.Background(), cfg, p, destCfg, tinyP, s); err == nil {
		t.Fatal("expected incompatible tiny destination model switch to fail")
	}
}

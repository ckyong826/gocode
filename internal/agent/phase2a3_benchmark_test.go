package agent_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/session/journal"
	"github.com/ckyong826/gocode/internal/testutil"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestUncertainRetryRequiresFreshApprovalEvenInFullAccess(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	// ModeFullAccess with nil approver normally auto-allows write!
	execNoApprover, err := tool.NewExecutor(reg, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := provider.ToolCall{ID: "c1", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
	// With WithFreshApprovalRequired(ctx), ModeFullAccess MUST deny when no approver exists!
	out, err := execNoApprover.Execute(tool.WithFreshApprovalRequired(t.Context()), call)
	if err != nil || out.Status != tool.StatusDenied {
		t.Fatalf("expected denial requiring fresh approval even in full-access: out=%+v err=%v", out, err)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(data) != "old" {
		t.Fatalf("file was mutated despite missing fresh approval: %q", data)
	}

	// With an explicit approver, fresh approval is requested and honored!
	asked := false
	execWithApprover, err := tool.NewExecutor(reg, tool.ModeFullAccess, func(_ context.Context, c provider.ToolCall) (bool, error) {
		asked = true
		return c.ID == "c1", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err = execWithApprover.Execute(tool.WithFreshApprovalRequired(t.Context()), call)
	if err != nil || out.Status != tool.StatusSucceeded || !asked {
		t.Fatalf("expected explicit fresh approval prompt and success: asked=%v out=%+v err=%v", asked, out, err)
	}
}

type benchCapProvider struct {
	scripted.Provider
	caps provider.Capabilities
}

func (p *benchCapProvider) Capabilities() provider.Capabilities { return p.caps }

// BenchmarkPhase2A3 exercises B09 (persistent task continuity, explicit resume,
// snapshot verification, and portable provider/model switch).
func BenchmarkPhase2A3(b *testing.B) {
	b.Run("B09_TaskContinuityResumeAndSwitch", func(b *testing.B) {
		root := b.TempDir()
		srcP := &benchCapProvider{caps: provider.Capabilities{Dialect: "deepseek", Model: "deepseek-reasoner", Window: 64000, Generation: 4096}}
		dstP := &benchCapProvider{caps: provider.Capabilities{Dialect: "openai", Model: "gpt-5", Window: 128000, Generation: 8000}}
		hist := []provider.Message{
			provider.UserMessage("Refactor task continuity safely."),
			{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
				{Kind: provider.ContentReasoning, Text: strings.Repeat("reasoning ", 40)},
				{Kind: provider.ContentText, Text: strings.Repeat("findings ", 40)},
			}},
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			path := filepath.Join(root, fmt.Sprintf("b09-%d.jsonl", i))
			j, err := journal.Create(path)
			if err != nil {
				b.Fatal(err)
			}
			scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "s1:main"}
			_ = j.Append(journal.Record{
				FormatVersion: 2, RecordID: "in-1", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
				Kind: journal.KindAcceptedInput, Input: &journal.Input{Text: "Refactor task continuity safely."},
			})
			svc := contextengine.NewTaskService(j, scope)
			_, err = svc.Create("c1", journal.TaskState{
				ID: "task-b09", Objective: "Task continuity benchmark", OriginalMsgRefs: []string{"in-1"},
			})
			if err != nil {
				_ = j.Close()
				b.Fatal(err)
			}
			b.StartTimer()
			resume, err := contextengine.ResumeSession(j, nil, scope, "FRESH_POLICY", nil, srcP, nil)
			if err != nil || len(resume.Tasks) != 1 {
				b.StopTimer()
				_ = j.Close()
				b.Fatalf("resume failed: %v", err)
			}
			e, err := contextengine.New(contextengine.Input{
				SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
				Instructions: "FRESH_POLICY", History: hist, Prompt: "Continue.", AgentJournal: j,
			}, srcP)
			if err != nil {
				b.StopTimer()
				_ = j.Close()
				b.Fatal(err)
			}
			rep, err := e.SwitchProviderModel(context.Background(), dstP, 0, "FRESH_POLICY", nil, nil)
			b.StopTimer()
			_ = j.Close()
			if err != nil || rep.StrippedOpaqueBlocks != 1 {
				b.Fatalf("switch failed: rep=%+v err=%v", rep, err)
			}
		}
	})
}

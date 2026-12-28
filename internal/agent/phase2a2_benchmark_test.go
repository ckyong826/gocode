package agent_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/session/journal"
)

// BenchmarkPhase2A2 exercises B03-B07 and B12 offline with deterministic
// scripted providers and real v2 journal persistence.
func BenchmarkPhase2A2(b *testing.B) {
	b.Run("B03_L0OffloadAndDedup", func(b *testing.B) {
		root := b.TempDir()
		payload := strings.Repeat("log line 0123456789abcdef\n", 400)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			j, err := journal.Create(filepath.Join(root, fmt.Sprintf("b03-%d.jsonl", i)))
			if err != nil {
				b.Fatal(err)
			}
			e, err := contextengine.New(contextengine.Input{
				SessionID: "s", TaskID: "t", AgentID: "a",
				Prompt: "inspect", AgentJournal: j, OffloadThreshold: 1024,
			}, &scripted.Provider{})
			if err != nil {
				b.Fatal(err)
			}
			prep, err := e.Prepare(context.Background())
			if err != nil {
				b.Fatal(err)
			}
			st, _ := prep.Send(context.Background())
			_ = st.Close()
			call := provider.ToolCall{ID: "c1", Name: "shell", ArgumentsJSON: `{"command":"dump"}`}
			if err := e.AppendAssistant(provider.Message{
				Role:    provider.RoleAssistant,
				Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: call}},
			}, provider.FinishToolCalls); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
			if err := e.AppendToolWithMeta(provider.ToolResult{CallID: "c1", Content: payload}, contextengine.ToolResultMeta{
				ToolName: "shell", SideEffecting: true, RecordID: "r1",
			}); err != nil {
				b.Fatal(err)
			}
			b.StopTimer()
			_ = j.Close()
		}
	})

	b.Run("B04_L1Reclaim", func(b *testing.B) {
		root := b.TempDir()
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			j, err := journal.Create(filepath.Join(root, fmt.Sprintf("b04-%d.jsonl", i)))
			if err != nil {
				b.Fatal(err)
			}
			e, err := contextengine.New(contextengine.Input{
				SessionID: "s", TaskID: "t", AgentID: "a",
				Prompt: "work", AgentJournal: j, TokenCap: 3400, OffloadThreshold: 400, OffloadPreviewBytes: 300,
			}, &scripted.Provider{})
			if err != nil {
				_ = j.Close()
				b.Fatal(err)
			}
			for step := 0; step < 5; step++ {
				prep, err := e.Prepare(context.Background())
				if err != nil {
					_ = j.Close()
					b.Fatal(err)
				}
				st, _ := prep.Send(context.Background())
				_ = st.Close()
				cid := fmt.Sprintf("c%d", step)
				call := provider.ToolCall{ID: cid, Name: "read", ArgumentsJSON: `{"path":"a.go","start_line":1,"end_line":20}`}
				_ = e.AppendAssistant(provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: call}}}, provider.FinishToolCalls)
				_ = e.AppendToolWithMeta(provider.ToolResult{CallID: cid, Content: fmt.Sprintf("v%d ", step) + strings.Repeat("x", 350)}, contextengine.ToolResultMeta{
					ToolName: "read", ArgumentsJSON: call.ArgumentsJSON, RecordID: "r" + cid,
				})
			}
			b.StartTimer()
			reclaimed, _, _, err := e.ReclaimL1()
			b.StopTimer()
			_ = j.Close()
			if err != nil || !reclaimed {
				b.Fatalf("L1 failed: reclaimed=%v err=%v", reclaimed, err)
			}
		}
	})

	b.Run("B05_L2Compact", func(b *testing.B) {
		root := b.TempDir()
		hist := []provider.Message{
			provider.UserMessage("Initial task"),
			{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("verbose history ", 80)}}},
		}
		p := funcProvider(func(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
			return (&scripted.Provider{Events: []provider.StreamEvent{
				{Type: provider.EventTextDelta, Text: "Compact summary."},
				{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
			}}).Stream(ctx, req)
		})
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			j, err := journal.Create(filepath.Join(root, fmt.Sprintf("b05-%d.jsonl", i)))
			if err != nil {
				b.Fatal(err)
			}
			e, err := contextengine.New(contextengine.Input{
				SessionID: "s", TaskID: "t", AgentID: "a",
				Prompt: "Continue", History: hist, AgentJournal: j,
			}, p)
			if err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
			out, err := e.Compact(context.Background(), contextengine.CompactionRequest{Origin: journal.CompactionManual})
			b.StopTimer()
			if err != nil || out.Status != journal.CompactionCompleted {
				b.Fatalf("L2 failed: out=%+v err=%v", out, err)
			}
			_ = j.Close()
		}
	})

	b.Run("B06_L3Reconstruct", func(b *testing.B) {
		root := b.TempDir()
		hist := []provider.Message{
			provider.UserMessage("Initial task"),
			{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("verbose history ", 100)}}},
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			j, err := journal.Create(filepath.Join(root, fmt.Sprintf("b06-%d.jsonl", i)))
			if err != nil {
				b.Fatal(err)
			}
			e, err := contextengine.New(contextengine.Input{
				SessionID: "s", TaskID: "t", AgentID: "a",
				Instructions: "Policy", Prompt: "Continue", History: hist, AgentJournal: j, TokenCap: 4000,
			}, scripted.NewSequence())
			if err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
			out, err := e.ReconstructL3(context.Background(), "bench L3", nil)
			b.StopTimer()
			if err != nil || out.Status != journal.CompactionCompleted {
				b.Fatalf("L3 failed: out=%+v err=%v", out, err)
			}
			_ = j.Close()
		}
	})

	b.Run("B07_L4RecoverableStop", func(b *testing.B) {
		root := b.TempDir()
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			j, err := journal.Create(filepath.Join(root, fmt.Sprintf("b07-%d.jsonl", i)))
			if err != nil {
				b.Fatal(err)
			}
			e, err := contextengine.New(contextengine.Input{
				SessionID: "s", TaskID: "t", AgentID: "a",
				Prompt: strings.Repeat("M", 1100), AgentJournal: j, TokenCap: 1256,
			}, &scripted.Provider{})
			if err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
			_, _, err = e.PrepareWithReduction(context.Background())
			b.StopTimer()
			var stop *contextengine.RecoverableStopError
			if !errors.As(err, &stop) {
				b.Fatalf("expected L4 stop, got %v", err)
			}
			_ = j.Close()
		}
	})

	b.Run("B12_ReplayFromSourceCursor", func(b *testing.B) {
		root := b.TempDir()
		path := filepath.Join(root, "b12.jsonl")
		j, err := journal.Create(path)
		if err != nil {
			b.Fatal(err)
		}
		scope := journal.RecordScope{SessionID: "s", TaskID: "t", AgentID: "a"}
		_ = j.Append(journal.Record{
			FormatVersion: 2, RecordID: "in-1", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
			Kind: journal.KindAcceptedInput, Input: &journal.Input{Text: "First"},
		})
		e, err := contextengine.New(contextengine.Input{
			SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
			Prompt: "First", History: []provider.Message{provider.UserMessage("Prev"), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("x ", 100)}}}},
			AgentJournal: j, TokenCap: 4000,
		}, scripted.NewSequence())
		if err != nil {
			b.Fatal(err)
		}
		if _, err := e.ReconstructL3(context.Background(), "seed commit", nil); err != nil {
			b.Fatal(err)
		}
		_ = j.Append(journal.Record{
			FormatVersion: 2, RecordID: "in-2", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
			Kind: journal.KindAcceptedInput, Input: &journal.Input{Text: "Second"},
		})
		_ = j.Close()

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			reopened, err := journal.Open(path)
			if err != nil {
				b.Fatal(err)
			}
			rep, err := contextengine.ReplayFromJournal(reopened, scope, "Policy")
			if err != nil || rep.ReplayedEvents < 1 {
				b.Fatalf("replay failed: rep=%+v err=%v", rep, err)
			}
			_ = reopened.Close()
		}
	})
}

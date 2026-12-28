package agent_test

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/session/journal"
	"github.com/ckyong826/gocode/internal/testutil"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestJournalledEditNoMatchIsRecoverable(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "original"})
	executor := nativeLoopExecutor(t, root, tool.ModeFullAccess, nil)
	j, err := journal.Create(filepath.Join(t.TempDir(), "agent.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	call := provider.ToolCall{ID: "e", Name: "edit", ArgumentsJSON: `{"path":"a.txt","old_text":"missing","new_text":"updated"}`}
	user := provider.UserMessage("Edit")
	p := scripted.NewSequence(
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{user}, Tools: executor.Definitions()}, Events: callEvents(call)},
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{user, assistantCall(call), resultMessage("e", "old_text must match exactly once", true)}, Tools: executor.Definitions()}, Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}},
	)
	a, err := agent.NewWithTools(p, executor, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.RunConversation(t.Context(), agent.ConversationInput{SessionID: "s", TaskID: "t", AgentID: "a", AgentJournal: j, Prompt: "Edit"}, nil)
	if err != nil || p.Verify() != nil || len(j.UncertainOperations()) != 0 {
		t.Fatalf("no-match edit stopped the session: %v, %v, %v", err, p.Verify(), j.UncertainOperations())
	}
}

func TestJournalledShellNonzeroExitContinues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := journal.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	reg, err := tool.NewNativeRegistry(t.TempDir(), tool.ShellConfig{
		Run: func(_ context.Context, _ string, stdout, _ io.Writer) (int, error) {
			_, err := io.WriteString(stdout, "test failed")
			return 1, err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	executor, err := tool.NewExecutor(reg, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	var received bool
	p := funcProvider(func(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
		if len(req.Messages) == 1 {
			return (&scripted.Provider{Events: callEvents(provider.ToolCall{ID: "test", Name: "shell", ArgumentsJSON: `{"command":"go test"}`})}).Stream(ctx, req)
		}
		result := req.Messages[len(req.Messages)-1].Content[0].Result
		received = result.IsError && result.CallID == "test" && strings.Contains(result.Content, "test failed")
		return (&scripted.Provider{Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}}).Stream(ctx, req)
	})
	a, err := agent.NewWithTools(p, executor, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	var streamed bool
	_, err = a.RunConversation(t.Context(), agent.ConversationInput{SessionID: "s", TaskID: "t", AgentID: "a", Prompt: "Run", AgentJournal: j}, func(event agent.AgentEvent) {
		if event.Type == agent.ToolOutputDelta && event.Output.CallID == "test" && event.Output.Text == "test failed" {
			streamed = true
		}
	})
	if !streamed {
		t.Error("missing provisional shell output")
	}
	if err != nil || !received || len(j.UncertainOperations()) != 0 {
		t.Fatalf("confirmed exit must be delivered as a failed tool result: received=%v uncertain=%v err=%v", received, j.UncertainOperations(), err)
	}
}

func TestFailedOutcomeSaveLeavesOperationUncertain(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := journal.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	executions := 0
	registry, err := tool.NewNativeRegistry(root, tool.ShellConfig{
		Run: func(_ context.Context, _ string, stdout, _ io.Writer) (int, error) {
			executions++
			if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("new"), 0600); err != nil {
				return -1, err
			}
			if err := os.WriteFile(path+".artifacts", nil, 0600); err != nil {
				return -1, err
			}
			_, err := io.WriteString(stdout, "tool output")
			return 0, err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	executor, err := tool.NewExecutor(registry, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := provider.ToolCall{ID: "c1", Name: "shell", ArgumentsJSON: `{"command":"echo ok"}`}
	p := scripted.NewSequence(scripted.Turn{
		Want:   provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("Run")}, Tools: executor.Definitions()},
		Events: callEvents(call),
	})
	a, err := agent.NewWithTools(p, executor, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	published := false
	_, err = a.RunConversation(t.Context(), agent.ConversationInput{
		SessionID: "s1", TaskID: "t1", AgentID: "a1", Prompt: "Run", AgentJournal: j,
	}, func(event agent.AgentEvent) {
		published = published || event.Type == agent.ToolCompleted
	})
	if err == nil || !strings.Contains(err.Error(), "effect uncertain") || p.Verify() != nil || published {
		t.Fatalf("run error=%v provider=%v published=%v", err, p.Verify(), published)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if len(reopened.UncertainOperations()) != 1 || executions != 1 {
		t.Fatalf("uncertain operations=%v executions=%d", reopened.UncertainOperations(), executions)
	}
}

func TestNativeWriteJournal(t *testing.T) {
	for _, tc := range []struct {
		name, result, contents string
		mode                   tool.Mode
		denied                 bool
	}{
		{"allowed", "file written", "new", tool.ModeFullAccess, false},
		{"denied", "permission denied: approval required", "old", tool.ModeDefault, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
			executor := nativeLoopExecutor(t, root, tc.mode, nil)
			call := provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
			user := provider.UserMessage("Write")
			p := scripted.NewSequence(
				scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{user}, Tools: executor.Definitions()}, Events: callEvents(call)},
				scripted.Turn{Want: provider.CompletionRequest{
					Messages: []provider.Message{user, assistantCall(call), resultMessage(call.ID, tc.result, tc.denied)}, Tools: executor.Definitions(),
				}, Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}},
			)
			a, err := agent.NewWithTools(p, executor, agent.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "agent.jsonl")
			j, err := journal.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			_, err = a.RunConversation(t.Context(), agent.ConversationInput{
				SessionID: "s1", TaskID: "t1", AgentID: "a1", Prompt: "Write", AgentJournal: j,
			}, nil)
			if err != nil || p.Verify() != nil {
				t.Fatalf("run error=%v, provider=%v", err, p.Verify())
			}
			if got, err := os.ReadFile(filepath.Join(root, "a.txt")); err != nil || string(got) != tc.contents {
				t.Fatalf("file=%q, error=%v, want %q", got, err, tc.contents)
			}
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			var kinds []journal.RecordKind
			var operationID string
			scan := bufio.NewScanner(f)
			for scan.Scan() {
				r, err := journal.DecodeRecord(scan.Bytes())
				if err != nil {
					t.Fatal(err)
				}
				kinds = append(kinds, r.Kind)
				switch r.Kind {
				case journal.KindIntent:
					operationID = r.OperationID
					if r.Intent.ToolCallID != call.ID || r.Intent.Target != "a.txt" {
						t.Fatalf("intent = %+v, want call %q on a.txt", r.Intent, call.ID)
					}
				case journal.KindStart:
					if r.OperationID != operationID || r.Start.Target != "a.txt" {
						t.Fatalf("start record does not match intent: %+v", r)
					}
				case journal.KindOutcome:
					if r.OperationID != operationID || !r.Outcome.Success || r.Outcome.Effect != journal.EffectChanged {
						t.Fatalf("outcome = %+v, want confirmed write", r.Outcome)
					}
				}
			}
			if err := scan.Err(); err != nil {
				t.Fatal(err)
			}
			want := []journal.RecordKind{journal.KindCompletedResponse, journal.KindToolResult, journal.KindCompletedResponse}
			if !tc.denied {
				want = []journal.RecordKind{journal.KindCompletedResponse, journal.KindIntent, journal.KindStart, journal.KindOutcome, journal.KindCompletedResponse}
			}
			if !slices.Equal(kinds, want) {
				t.Fatalf("journal kinds = %v, want %v", kinds, want)
			}
		})
	}
}

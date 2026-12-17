package agent_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/tool"
	"github.com/ckyong826/gocode/internal/trace"
)

func TestContextByteAdmissionAllRunEntrypoints(t *testing.T) {
	prompt := strings.Repeat("x", agent.DefaultContextBytes+1)
	for _, mode := range []string{"run", "trace", "conversation", "conversation_events"} {
		t.Run(mode, func(t *testing.T) {
			// The zero-turn scripted provider records any unexpected dispatch.
			p := scripted.NewSequence()
			a := agent.New(p)
			var terminal agent.EventType
			emit := func(e agent.AgentEvent) { terminal = e.Type }
			ctx := context.Background()
			input := agent.ConversationInput{Prompt: prompt}
			var err error
			switch mode {
			case "run":
				err = a.Run(ctx, prompt, emit)
			case "trace":
				var output bytes.Buffer
				rec, recErr := trace.NewRecorder(&output)
				if recErr != nil {
					t.Fatal(recErr)
				}
				err = a.RunWithTrace(ctx, prompt, emit, rec)
				if strings.Contains(output.String(), "model.started") {
					t.Fatal("trace recorded model dispatch for rejected request")
				}
			case "conversation":
				_, err = a.RunConversation(ctx, input, emit)
			case "conversation_events":
				_, err = a.RunConversationWithEvents(ctx, input, func(_ context.Context, e agent.AgentEvent) {
					emit(e)
				})
			}
			var limit *agent.LimitError
			if !errors.As(err, &limit) || limit.Reason != agent.LimitContextBytes ||
				limit.Limit != agent.DefaultContextBytes || limit.Used <= limit.Limit {
				t.Fatalf("expected normalized context rejection, got %v", err)
			}
			if terminal != agent.RunLimitReached || p.Verify() != nil {
				t.Fatalf("terminal=%s provider=%v", terminal, p.Verify())
			}
		})
	}
}

func TestToolResultOverflowStopsBeforeSecondDispatch(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "large.txt"), []byte(strings.Repeat("x", 48<<10)), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	executor, err := tool.NewExecutor(reg, tool.ModeReadOnly, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		bytes  int
		tokens int
		reason agent.LimitReason
	}{
		{"normalized", 12 << 10, 128 << 10, agent.LimitContextBytes},
		{"tokens", agent.DefaultContextBytes, 12 << 10, agent.LimitContextTokens},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := scripted.NewSequence(scripted.Turn{
				Want: provider.CompletionRequest{
					Messages: []provider.Message{provider.UserMessage("inspect")},
					Tools:    reg.Definitions(),
				},
				Events: []provider.StreamEvent{
					{Type: provider.EventToolCallStart, CallID: "c", Name: "read"},
					{Type: provider.EventToolArgumentsDelta, CallID: "c", Text: `{"path":"large.txt"}`},
					{Type: provider.EventToolCallEnd, CallID: "c"},
					{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls},
				},
			})
			a, err := agent.NewWithTools(p, executor, agent.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			var calls, successes int
			result, err := a.RunConversation(context.Background(), agent.ConversationInput{
				Prompt: "inspect", MaxContextBytes: tc.bytes, MaxContextTokens: tc.tokens,
			}, func(e agent.AgentEvent) {
				if e.Type == agent.ModelStarted {
					calls++
				}
				if e.Type == agent.ToolCompleted && e.Result.Status == tool.StatusSucceeded {
					successes++
				}
			})
			var limit *agent.LimitError
			if !errors.As(err, &limit) || limit.Reason != tc.reason {
				t.Fatalf("expected %s, got %v", tc.reason, err)
			}
			if calls != 1 || successes != 1 || result.Messages != nil || p.Verify() != nil {
				t.Fatalf("unexpected dispatch or committed history: calls=%d successes=%d provider=%v", calls, successes, p.Verify())
			}
		})
	}
}

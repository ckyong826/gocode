package agent_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider/scripted"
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

package contextengine_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/ckyong826/gocode/internal/provider/scripted"
)

type metadataOnly struct {
	scripted.Provider
}

func (*metadataOnly) Capabilities() provider.Capabilities {
	return provider.Capabilities{Window: 64000, Generation: 4000}
}

func TestFallbackBudgetIndependentOfPreparation(t *testing.T) {
	adapter, err := openai.New(openai.Config{Model: "test", APIKey: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []provider.Provider{&scripted.Provider{}, adapter} {
		e, err := contextengine.New(contextengine.Input{Prompt: strings.Repeat("x", 40000)}, p)
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.Prepare(context.Background())
		var limit *contextengine.Limit
		if !errors.As(err, &limit) || limit.Kind != "tokens" || limit.Bound != 32512 {
			t.Fatalf("%T: inconsistent fallback: %v", p, err)
		}
	}
	e, err := contextengine.New(contextengine.Input{Prompt: strings.Repeat("x", 40000)}, &metadataOnly{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Prepare(context.Background()); err != nil || e.Snapshot().Budget.Hard != 59744 {
		t.Fatalf("capability-only adapter ignored: %+v %v", e.Snapshot(), err)
	}
}

func TestCalibratedAppendAdmitsOnlyWithReportedUsage(t *testing.T) {
	for _, known := range []bool{true, false} {
		t.Run(fmt.Sprint(known), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c\",\"type\":\"function\",\"function\":{\"name\":\"read\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
				if known {
					fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":6000,\"completion_tokens\":30}}\n\n")
				}
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer server.Close()
			p, err := openai.New(openai.Config{Model: "test", APIKey: "test", Endpoint: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			e, err := contextengine.New(contextengine.Input{Prompt: strings.Repeat("x", 25000)}, p)
			if err != nil {
				t.Fatal(err)
			}
			first, err := e.Prepare(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// Usage without a dispatched response cannot alter admission.
			e.Observe(provider.Usage{Known: true, InputTokens: 1})
			stream, err := first.Send(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var usage provider.Usage
			for stream.Next() {
				if ev := stream.Event(); ev.Type == provider.EventResponseCompleted {
					usage = ev.Usage
				}
			}
			if err := errors.Join(stream.Err(), stream.Close()); err != nil {
				t.Fatal(err)
			}
			e.Observe(usage)
			e.Observe(provider.Usage{Known: true, InputTokens: 1})
			call := provider.ToolCall{ID: "c", Name: "read", ArgumentsJSON: "{}"}
			if err := e.AppendAssistant(provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: call}}}, provider.FinishToolCalls); err != nil {
				t.Fatal(err)
			}
			if err := e.AppendTool(provider.ToolResult{CallID: "c", Content: strings.Repeat("y", 12000)}); err != nil {
				t.Fatal(err)
			}
			second, err := e.Prepare(ctx)
			if known {
				if err != nil {
					t.Fatal(err)
				}
				// Two appended wire messages, charged at 32 tokens each,
				// plus every added serialized byte; fixed reserve is in Budget.
				want := 6000 + second.WireBytes() - first.WireBytes() + 64
				if second.WireBytes() <= e.Snapshot().Budget.Hard || e.Snapshot().Tokens != want {
					t.Fatalf("calibration not active: %+v wire=%d want=%d", e.Snapshot(), second.WireBytes(), want)
				}
			} else {
				var limit *contextengine.Limit
				if !errors.As(err, &limit) || limit.Kind != "tokens" {
					t.Fatalf("missing usage allowed optimistic admission: %v", err)
				}
			}
		})
	}
}

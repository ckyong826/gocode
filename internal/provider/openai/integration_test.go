package openai_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/ckyong826/gocode/internal/testutil"
	"github.com/ckyong826/gocode/internal/tool"
	"github.com/ckyong826/gocode/internal/trace"
)

func TestO005_HTTPAgentToolTrace(t *testing.T) {
	for _, dialect := range []openai.Dialect{openai.DialectOpenAI, openai.DialectDeepSeek} {
		for _, complete := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/complete=%v", dialect, complete), func(t *testing.T) {
				testHTTPAgentToolTrace(t, dialect, complete)
			})
		}
	}
}

func testHTTPAgentToolTrace(t *testing.T, dialect openai.Dialect, complete bool) {
	t.Helper()
	root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
	r, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	definitions := r.Definitions()
	var turns atomic.Int32
	p := dialectAdapter(t, dialect, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role       string
				Content    string
				ToolCallID string            `json:"tool_call_id"`
				ToolCalls  []json.RawMessage `json:"tool_calls"`
			}
			Tools []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Tools) != len(definitions) {
			t.Errorf("invalid request: got %d tools, want %d, decode error %v", len(req.Tools), len(definitions), err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for i, definition := range definitions {
			if req.Tools[i].Function.Name != definition.Name {
				t.Errorf("tool %d: got %q, want %q", i, req.Tools[i].Function.Name, definition.Name)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch turns.Add(1) {
		case 1:
			if len(req.Messages) != 1 || req.Messages[0].Content != "private-prompt" {
				t.Error("unexpected initial request")
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"private-provider-id\",\"function\":{\"name\":\"write\",\"arguments\":\"{\\\"path\\\":\\\"a.txt\\\",\"}}]}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"content\\\":\\\"private-new-value\\\"}\"}}]}}]}\n\n")
			if dialect == openai.DialectDeepSeek {
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":10}}\n\n")
			} else {
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
			}
			if complete {
				fmt.Fprint(w, "data: [DONE]\n\n")
			}
		case 2:
			if len(req.Messages) != 3 || req.Messages[1].Role != "assistant" || len(req.Messages[1].ToolCalls) != 1 ||
				req.Messages[2].Role != "tool" || req.Messages[2].ToolCallID != "private-provider-id" || req.Messages[2].Content != "file written" {
				t.Errorf("tool result not correlated: %#v", req.Messages)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"private-final-text\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Error("unexpected additional model request")
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	e, err := tool.NewExecutor(r, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := agent.NewWithTools(p, e, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	rec, err := trace.NewRecorder(&buf)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var terminal agent.EventType
	err = a.RunWithTrace(ctx, "private-prompt", func(event agent.AgentEvent) { terminal = event.Type }, rec)
	data, readErr := os.ReadFile(filepath.Join(root, "a.txt"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if complete {
		if err != nil || terminal != agent.RunCompleted || turns.Load() != 2 || string(data) != "private-new-value" {
			t.Fatalf("error=%v terminal=%s turns=%d file=%q", err, terminal, turns.Load(), data)
		}
		if !strings.Contains(buf.String(), `"status":"succeeded"`) {
			t.Fatal("missing successful tool metadata")
		}
	} else if err == nil || terminal != agent.RunFailed || turns.Load() != 1 || string(data) != "old" || strings.Contains(buf.String(), "tool.requested") {
		t.Fatalf("truncated response allowed execution: error=%v terminal=%s file=%q", err, terminal, data)
	}
	for _, raw := range []string{"private-prompt", "private-provider-id", "private-new-value", "private-final-text", "a.txt"} {
		if strings.Contains(buf.String(), raw) {
			t.Fatal("trace exposed private content")
		}
	}
}

func TestO013_ThinkingToolResponseValidatedBeforeExecution(t *testing.T) {
	for _, reasoning := range []bool{false, true} {
		t.Run(fmt.Sprintf("reasoning=%v", reasoning), func(t *testing.T) {
			root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
			var turns atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				switch turns.Add(1) {
				case 1:
					if reasoning {
						fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"reason\"}}]}\n\n")
					}
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"w\",\"function\":{\"name\":\"write\",\"arguments\":\"{\\\"path\\\":\\\"a.txt\\\",\\\"content\\\":\\\"new\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
				case 2:
					var body struct {
						Messages []struct {
							Reasoning string `json:"reasoning_content"`
						}
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 3 || body.Messages[1].Reasoning != "reason" {
						t.Error("missing reasoning history")
					}
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				}
			}))
			defer server.Close()
			p, err := openai.New(openai.Config{Dialect: openai.DialectDeepSeek, Endpoint: server.URL, Model: "test", APIKey: "test", Thinking: true})
			if err != nil {
				t.Fatal(err)
			}
			reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
			if err != nil {
				t.Fatal(err)
			}
			executor, err := tool.NewExecutor(reg, tool.ModeFullAccess, nil)
			if err != nil {
				t.Fatal(err)
			}
			a, err := agent.NewWithTools(p, executor, agent.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			requested := false
			err = a.Run(ctx, "write", func(e agent.AgentEvent) {
				requested = requested || e.Type == agent.ToolRequested
			})
			data, readErr := os.ReadFile(filepath.Join(root, "a.txt"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if reasoning {
				if err != nil || !requested || turns.Load() != 2 || string(data) != "new" {
					t.Fatalf("valid thinking response failed: %v", err)
				}
			} else if err == nil || requested || turns.Load() != 1 || string(data) != "old" {
				t.Fatal("incompatible thinking response allowed side effect")
			}
		})
	}
}

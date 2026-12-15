package agent_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestScopedBatchFitsUnknownModelBudgetAndWaitsForObservation(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "nested")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	rules := strings.Repeat("rule-old", 1024)
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(rules), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "out.txt")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			http.Error(w, "read failed", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch requests.Add(1) {
		case 1:
			for i := 0; i < 4; i++ {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":%d,\"id\":\"defer-%d\",\"type\":\"function\",\"function\":{\"name\":\"write\",\"arguments\":%q}}]}}]}\n\n", i, i, `{"path":"nested/out.txt","content":"ok"}`)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		case 2:
			if strings.Count(string(body), rules) != 1 || len(body) > 32512 {
				t.Errorf("expected one full guidance delivery within budget; wire=%d copies=%d", len(body), strings.Count(string(body), rules))
			}
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Error("mutation happened before model observation")
			}
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"retry\",\"type\":\"function\",\"function\":{\"name\":\"write\",\"arguments\":%q}}]},\"finish_reason\":\"tool_calls\"}]}\n\n", `{"path":"nested/out.txt","content":"ok"}`)
		case 3:
			if data, err := os.ReadFile(target); err != nil || string(data) != "ok" {
				t.Errorf("observed retry did not execute: %q %v", data, err)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n")
		default:
			t.Error("unexpected dispatch")
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		// Deliberately omit usage: deduplication must work even with the
		// conservative full-wire fallback, not rely on calibration.
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	p, err := openai.New(openai.Config{Model: "test", APIKey: "test", Endpoint: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	exec, err := tool.NewExecutor(reg, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := agent.NewWithTools(p, exec, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	var deferrals, succeeded int
	res, err := a.RunConversation(context.Background(), agent.ConversationInput{Prompt: "write the file"}, func(e agent.AgentEvent) {
		if e.Type == agent.ToolCompleted {
			if e.Result.Failure == tool.FailureGuidance {
				deferrals++
			}
			if e.Result.Status == tool.StatusSucceeded {
				succeeded++
			}
		}
	})
	if err != nil || len(res.Messages) == 0 || requests.Load() != 3 || deferrals != 4 || succeeded != 1 {
		t.Fatalf("batch failed: %v requests=%d deferrals=%d succeeded=%d", err, requests.Load(), deferrals, succeeded)
	}
}

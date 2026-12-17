package openai_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
)

func TestPreparedWireIsFrozen(t *testing.T) {
	var body string
	p := adapter(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	req := provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("original")}}
	prepared, err := p.Prepare(req)
	if err != nil {
		t.Fatal(err)
	}
	req.Messages[0].Content[0].Text = "changed"
	s, err := prepared.Send(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for s.Next() {
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if len(body) != prepared.WireBytes() || !strings.Contains(body, "original") || strings.Contains(body, "changed") {
		t.Fatal("wire request changed after preparation")
	}
	if _, err := prepared.Send(context.Background()); err == nil {
		t.Fatal("prepared request dispatched twice")
	}
}

func TestThinkingSyntheticUserCannotDischargeReasoning(t *testing.T) {
	p, err := openai.New(openai.Config{Dialect: openai.DialectDeepSeek, Model: "test", APIKey: "test", Thinking: true})
	if err != nil {
		t.Fatal(err)
	}
	req := provider.CompletionRequest{Messages: []provider.Message{
		provider.UserMessage("real"),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: provider.ToolCall{ID: "c", Name: "read", ArgumentsJSON: "{}"}}}},
		{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: "c"}}}},
		provider.UserMessage("synthetic"),
	}}
	if _, err := p.Prepare(req); provider.Classify(err) != provider.FailureInvalid {
		t.Fatalf("synthetic turn not rejected: %v", err)
	}
}

func TestStructuredHTTPFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		kind   provider.FailureKind
	}{
		{400, `{"error":{"code":"context_length_exceeded","message":"secret"}}`, provider.FailureContext},
		{400, `{"error":{"message":"context length exceeded secret"}}`, provider.FailureInvalid},
		{401, "secret", provider.FailureAuth},
		{403, "secret", provider.FailurePermission},
		{429, "secret", provider.FailureRate},
		{503, "secret", provider.FailureTransient},
	} {
		p := adapter(t, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, tc.body, tc.status)
		})
		_, err := events(t, p, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("x")}})
		if provider.Classify(err) != tc.kind || strings.Contains(err.Error(), "secret") {
			t.Fatalf("status=%d kind=%s err=%v", tc.status, provider.Classify(err), err)
		}
	}
}

func TestPreparedRejectsMalformedToolGroups(t *testing.T) {
	for _, thinking := range []bool{false, true} {
		p, err := openai.New(openai.Config{Dialect: openai.DialectDeepSeek, Model: "test", APIKey: "test", Thinking: thinking})
		if err != nil {
			t.Fatal(err)
		}
		user := provider.UserMessage("inspect")
		call := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
			{Kind: provider.ContentReasoning, Text: "reasoning"},
			{Kind: provider.ContentToolCall, Call: provider.ToolCall{ID: "a", Name: "read", ArgumentsJSON: "{}"}},
			{Kind: provider.ContentToolCall, Call: provider.ToolCall{ID: "b", Name: "read", ArgumentsJSON: "{}"}},
		}}
		result := func(id string) provider.Message {
			return provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: id}}}}
		}
		fakeStop := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: "done"}}}
		for _, history := range [][]provider.Message{
			{user, call},
			{user, call, result("b"), result("a")},
			{user, call, result("a"), fakeStop, user},
			{user, call, result("a"), result("b"), user},
			{user, call, result("a"), result("b"), call, result("a"), result("b")},
		} {
			if _, err := p.Prepare(provider.CompletionRequest{Messages: history}); provider.Classify(err) != provider.FailureInvalid {
				t.Fatalf("thinking=%v invalid tool group accepted: %v", thinking, err)
			}
		}
		if _, err := p.Prepare(provider.CompletionRequest{Messages: []provider.Message{user, call, result("a"), result("b")}}); err != nil {
			t.Fatalf("valid continuation rejected: %v", err)
		}
	}
}

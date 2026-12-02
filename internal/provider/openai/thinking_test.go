package openai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
)

func TestO010_ThinkingWireHistory(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Thinking map[string]string
			Messages []struct {
				Role      string
				Reasoning *string `json:"reasoning_content"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Thinking["type"] != "enabled" ||
			len(body.Messages) != 4 || body.Messages[1].Reasoning == nil || *body.Messages[1].Reasoning != "prior reasoning" {
			t.Error("reasoning history not preserved")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	p, err := openai.New(openai.Config{Dialect: openai.DialectDeepSeek, Endpoint: server.URL, Model: "deepseek-flash", APIKey: "test", Thinking: true})
	if err != nil {
		t.Fatal(err)
	}
	req := provider.CompletionRequest{Messages: []provider.Message{
		provider.UserMessage("first"),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentReasoning, Text: "prior reasoning"}, {Kind: provider.ContentText, Text: "first answer"}}},
		provider.UserMessage("next"),
		provider.UserMessage("continue"),
	}}
	got, err := events(t, p, req)
	if err != nil || len(got) != 3 || got[0].Type != provider.EventReasoningDelta || got[0].Text != "thinking" || got[1].Type != provider.EventTextDelta || got[2].Type != provider.EventResponseCompleted {
		t.Fatalf("unexpected stream: %v %v", got, err)
	}
}

func TestO011_ThinkingRequiresSupportedDialect(t *testing.T) {
	if _, err := openai.New(openai.Config{Model: "test", APIKey: "test", Thinking: true}); err == nil {
		t.Fatal("unsupported thinking mode accepted")
	}
}

func TestO012_ThinkingRejectsMissingCurrentToolReasoning(t *testing.T) {
	p, err := openai.New(openai.Config{Dialect: openai.DialectDeepSeek, Endpoint: "http://127.0.0.1:1", Model: "test", APIKey: "test", Thinking: true})
	if err != nil {
		t.Fatal(err)
	}
	call := provider.ToolCall{ID: "c", Name: "read", ArgumentsJSON: "{}"}
	req := provider.CompletionRequest{Messages: []provider.Message{
		provider.UserMessage("read"),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: call}}},
		{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: "c", Content: "ok"}}}},
	}}
	if stream, err := p.Stream(context.Background(), req); stream != nil || err == nil || !strings.Contains(err.Error(), "lacks provider reasoning") {
		t.Fatalf("incompatible request was not rejected locally: %v %v", stream, err)
	}
}

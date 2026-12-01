package openai_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

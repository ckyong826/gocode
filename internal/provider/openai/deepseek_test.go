package openai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
)

func TestO008_DeepSeekRequestAndUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-deepseek-key" ||
			string(body["model"]) != `"deepseek-flash"` ||
			string(body["max_tokens"]) != "128" || body["max_completion_tokens"] != nil ||
			string(body["thinking"]) != `{"type":"disabled"}` {
			t.Error("incorrect DeepSeek request profile")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"}}],\"usage\":null}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	p, err := openai.New(openai.Config{Dialect: openai.DialectDeepSeek, Endpoint: server.URL, Model: "deepseek-flash", APIKey: "test-deepseek-key", MaxCompletionTokens: 128})
	if err != nil {
		t.Fatal(err)
	}
	got, err := events(t, p, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("x")}})
	want := []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "OK"},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop, Usage: provider.Usage{Known: true, InputTokens: 10, OutputTokens: 2}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("events=%#v error=%v", got, err)
	}
}

func TestO009_RejectUnexpectedReasoningAndUsage(t *testing.T) {
	for _, payload := range []string{
		`{"choices":[{"delta":{"reasoning_content":"private reasoning"}}]}`,
		`{"choices":[{"delta":{"content":"x"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":-1,"completion_tokens":1}}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+payload+"\n\ndata: [DONE]\n\n")
		}))
		p, err := openai.New(openai.Config{Dialect: openai.DialectDeepSeek, Endpoint: server.URL, Model: "deepseek-flash", APIKey: "test-key"})
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		s, err := p.Stream(context.Background(), provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("x")}})
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		for s.Next() {
			if s.Event().Type == provider.EventResponseCompleted {
				t.Error("invalid response completed")
			}
		}
		if s.Err() == nil {
			t.Error("invalid response accepted")
		}
		s.Close()
		server.Close()
	}
}

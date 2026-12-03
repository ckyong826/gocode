package openai_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
)

func adapter(t *testing.T, handler http.HandlerFunc) *openai.Provider {
	t.Helper()
	return dialectAdapter(t, openai.DialectOpenAI, handler)
}

func dialectAdapter(t *testing.T, dialect openai.Dialect, handler http.HandlerFunc) *openai.Provider {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	p, err := openai.New(openai.Config{Dialect: dialect, Endpoint: server.URL, Model: "test-model", APIKey: "test-key"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func events(t *testing.T, p *openai.Provider, req provider.CompletionRequest) ([]provider.StreamEvent, error) {
	t.Helper()
	s, err := p.Stream(context.Background(), req)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var result []provider.StreamEvent
	for s.Next() {
		result = append(result, s.Event())
	}
	return result, s.Err()
}

func TestO001_RequestAndStream(t *testing.T) {
	p := adapter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("missing HTTP request contract")
		}
		var body struct {
			Model               string
			Stream              bool
			MaxCompletionTokens int `json:"max_completion_tokens"`
			Messages            []struct {
				Role       string
				ToolCallID string            `json:"tool_call_id"`
				ToolCalls  []json.RawMessage `json:"tool_calls"`
				Content    string
			}
			Tools []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "test-model" || !body.Stream || body.MaxCompletionTokens != 8192 || len(body.Messages) != 3 || len(body.Tools) != 1 {
			t.Errorf("invalid request: %#v, %v", body, err)
		} else if body.Messages[1].Role != "assistant" || len(body.Messages[1].ToolCalls) != 1 || body.Messages[2].ToolCallID != "prior" {
			t.Error("missing assistant call/result correlation")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": comment\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Checking\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"a\",\"type\":\"function\",\"function\":{\"name\":\"read\",\"arguments\":\"{\"}},{\"index\":1,\"id\":\"b\",\"type\":\"function\",\"function\":{\"name\":\"read\",\"arguments\":\"{}\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":7}}\n\ndata: [DONE]\n\n")
	})
	req := provider.CompletionRequest{Messages: []provider.Message{
		provider.UserMessage("read"),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: provider.ToolCall{ID: "prior", Name: "read", ArgumentsJSON: "{}"}}}},
		{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: "prior", Content: "ok"}}}},
	}, Tools: []provider.ToolDefinition{{Name: "read", Description: "read", ParametersJSON: `{"type":"object"}`}}}
	got, err := events(t, p, req)
	want := []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "Checking"},
		{Type: provider.EventToolCallStart, CallID: "a", Name: "read"},
		{Type: provider.EventToolArgumentsDelta, CallID: "a", Text: "{"},
		{Type: provider.EventToolCallStart, CallID: "b", Name: "read"},
		{Type: provider.EventToolArgumentsDelta, CallID: "b", Text: "{}"},
		{Type: provider.EventToolArgumentsDelta, CallID: "a", Text: "}"},
		{Type: provider.EventToolCallEnd, CallID: "a"},
		{Type: provider.EventToolCallEnd, CallID: "b"},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls, Usage: provider.Usage{Known: true, InputTokens: 12, OutputTokens: 7}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("events=%#v error=%v", got, err)
	}
}

func TestO002_RejectInvalidStreams(t *testing.T) {
	for _, payload := range []string{
		"data: {\n\n", "data: [DONE]\n\n",
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n",
		"data: {\"error\":{\"message\":\"secret\"}}\n\n",
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{}\"}}]}}]}\n\n",
		"data: " + strings.Repeat("x", 2<<20) + "\n\n",
	} {
		p := adapter(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, payload)
		})
		got, err := events(t, p, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("x")}})
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("expected safe protocol error, got %v", err)
		}
		for _, e := range got {
			if e.Type == provider.EventResponseCompleted {
				t.Fatal("incomplete response completed")
			}
		}
	}
}

func TestO003_HTTPErrorAndRequestLimit(t *testing.T) {
	p := adapter(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "secret", http.StatusTooManyRequests)
	})
	_, err := events(t, p, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("x")}})
	if err == nil || !strings.Contains(err.Error(), "429") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error=%v", err)
	}
	_, err = events(t, p, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage(strings.Repeat("x", 9<<20))}})
	if !errors.Is(err, provider.ErrRequestLimit) {
		t.Fatalf("error=%v", err)
	}
}

func TestO004_CancelBlockedRead(t *testing.T) {
	p := adapter(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := p.Stream(ctx, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("x")}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	done := make(chan error, 1)
	go func() {
		if s.Next() {
			done <- errors.New("unexpected event")
			return
		}
		done <- s.Err()
	}()
	// No response data is available; Next must remain blocked until cancel.
	select {
	case err := <-done:
		t.Fatalf("Next returned before cancellation: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error=%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked Next did not unblock")
	}
}

func TestLiveSmoke(t *testing.T) {
	if os.Getenv("GOCODE_LIVE_SMOKE") != "1" {
		t.Skip("opt-in only; no paid calls in CI")
	}
	cfg := openai.Config{
		Dialect:             openai.Dialect(os.Getenv("GOCODE_PROVIDER")),
		Model:               os.Getenv("GOCODE_MODEL"),
		MaxCompletionTokens: 128,
	}
	if cfg.Dialect == "" {
		cfg.Dialect = openai.DialectOpenAI
	}
	if cfg.Dialect == openai.DialectDeepSeek && cfg.Model == "" {
		cfg.Model = "deepseek-flash"
	}
	key, err := cfg.Dialect.ResolveAPIKey(os.Getenv)
	if err != nil || cfg.Model == "" {
		t.Fatal("provider API key and model are required")
	}
	cfg.APIKey = key
	// Use the selected provider's official endpoint for the credentialed test.
	p, err := openai.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := p.Stream(ctx, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("Reply with OK only.")}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var text strings.Builder
	var completed bool
	for s.Next() {
		e := s.Event()
		if e.Type == provider.EventTextDelta {
			text.WriteString(e.Text)
		}
		completed = completed || e.Type == provider.EventResponseCompleted && e.FinishReason == provider.FinishStop
	}
	if s.Err() != nil || !completed || text.Len() == 0 {
		t.Fatal("live response did not complete")
	}
}

func TestO006_StreamTerminalAndClose(t *testing.T) {
	p := adapter(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := p.Stream(ctx, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("x")}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.Next() || s.Event().Type != provider.EventResponseCompleted || s.Next() || s.Err() != nil {
		t.Fatal("expected clean completion")
	}
	cancel()
	if s.Next() || s.Err() != nil || s.Close() != nil || s.Close() != nil || s.Next() {
		t.Fatal("exhaustion and close must be terminal and idempotent")
	}
}

func TestO007_RedirectNotFollowed(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("redirect followed")
	}))
	defer target.Close()
	p := adapter(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	})
	_, err := events(t, p, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("x")}})
	if err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("expected redirect rejection: %v", err)
	}
}

func TestRateLimitRetryHint(t *testing.T) {
	for _, tc := range []struct{ header, want string }{
		{"15", "retry after 15 seconds"},
		{"Mon, 02 Jan 2006 15:04:05 GMT", "retry at 2006-01-02T15:04:05Z"},
		{"untrusted secret", "model rate limit (HTTP 429)"},
	} {
		p := adapter(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", tc.header)
			http.Error(w, "secret body", http.StatusTooManyRequests)
		})
		_, err := events(t, p, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("x")}})
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
			t.Fatalf("error=%v", err)
		}
	}
}

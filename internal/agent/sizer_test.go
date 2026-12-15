package agent

import (
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
)

func TestRequestSizerParity(t *testing.T) {
	req := provider.CompletionRequest{
		Tools: []provider.ToolDefinition{{
			Name:           "read",
			Description:    "Read a file",
			ParametersJSON: `{"type":"object","properties":{"path":{"type":"string"}}}`,
		}},
	}
	var sizer requestSizer

	check := func() {
		t.Helper()
		got, err := sizer.Size(req)
		if err != nil {
			t.Fatal(err)
		}
		want, err := measureRequest(req)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("requestSizer.Size = %d, want %d (messages=%d)", got, want, len(req.Messages))
		}
	}

	check() // empty messages (null)
	req.Messages = append(req.Messages, provider.UserMessage("first prompt"))
	check() // 0 -> 1 message
	req.Messages = append(req.Messages, provider.Message{
		Role: provider.RoleAssistant,
		Content: []provider.ContentBlock{
			{Kind: provider.ContentReasoning, Text: "thinking step"},
			{Kind: provider.ContentText, Text: "calling read"},
			{Kind: provider.ContentToolCall, Call: provider.ToolCall{ID: "call-1", Name: "read", ArgumentsJSON: `{"path":"a.go"}`}},
		},
	})
	check()
	req.Messages = append(req.Messages, provider.Message{
		Role:    provider.RoleTool,
		Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: "call-1", Content: "file body"}}},
	})
	check()
	check() // unchanged

	// Same count replacement, changed old prefix followed by append, reorder,
	// schema changes and shrink must all match a fresh serialization.
	req.Messages[0].Content[0].Text = strings.Repeat("x", 4097)
	check()
	req.Messages[0].Content[0].Text = "changed again"
	req.Messages = append(req.Messages, provider.UserMessage("new"))
	check()
	req.Messages[0], req.Messages[1] = req.Messages[1], req.Messages[0]
	check()
	req.Tools[0].ParametersJSON = `{"type":"object"}`
	check()
	req.Tools = nil
	check()
	req.Tools = []provider.ToolDefinition{}
	check()
	req.Messages = req.Messages[:1]
	check()
	req.Messages[0].Content = nil
	check()
	req.Messages[0].Content = []provider.ContentBlock{}
	check()
	req.Messages = []provider.Message{}
	check()
	req.Messages = nil
	check()
}

func benchmarkMessages(n int) provider.CompletionRequest {
	req := provider.CompletionRequest{
		Messages: make([]provider.Message, 0, n),
	}
	for i := 0; i < n; i++ {
		if i%2 == 0 {
			req.Messages = append(req.Messages, provider.UserMessage("turn prompt with enough payload to reflect realistic json size"))
		} else {
			req.Messages = append(req.Messages, provider.Message{
				Role: provider.RoleAssistant,
				Content: []provider.ContentBlock{
					{Kind: provider.ContentText, Text: "assistant response with realistic text payload across multiple turns"},
				},
			})
		}
	}
	return req
}

func BenchmarkMeasureRequest32Turns(b *testing.B) {
	full := benchmarkMessages(32)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		req := provider.CompletionRequest{}
		for j := range full.Messages {
			req.Messages = append(req.Messages, full.Messages[j])
			if _, err := measureRequest(req); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkRequestSizer32Turns(b *testing.B) {
	full := benchmarkMessages(32)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		req := provider.CompletionRequest{}
		var sizer requestSizer
		for j := range full.Messages {
			req.Messages = append(req.Messages, full.Messages[j])
			if _, err := sizer.Size(req); err != nil {
				b.Fatal(err)
			}
		}
	}
}

package protocol_test

import (
	"testing"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
)

func TestValidateCompletedHistory(t *testing.T) {
	user := provider.UserMessage("inspect")
	call := func(id, args string) provider.ContentBlock {
		return provider.ContentBlock{Kind: provider.ContentToolCall, Call: provider.ToolCall{
			ID: id, Name: "read", ArgumentsJSON: args,
		}}
	}
	assistant := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
		call("a", `{"path":"a.go"}`), call("b", `{"path":"b.go"}`),
	}}
	result := func(id string) provider.Message {
		return provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{
			{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: id, Content: "captured"}},
		}}
	}
	stop := provider.Message{Role: provider.RoleAssistant}
	duplicate := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
		call("a", "{}"), call("a", "{}"),
	}}
	badArgs := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
		call("a", "[]"),
	}}
	badPayload := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
		{Kind: provider.ContentText, Text: "answer", Call: provider.ToolCall{ID: "unexpected"}},
	}}
	for _, tc := range []struct {
		name     string
		messages []provider.Message
		wantErr  string
	}{
		{"empty history", nil, ""},
		{"empty completed assistant", []provider.Message{user, stop}, ""},
		{"ordered tools", []provider.Message{user, assistant, result("a"), result("b"), stop}, ""},
		{"pending user", []provider.Message{user}, "incomplete conversation history"},
		{"pending tools", []provider.Message{user, assistant, result("a")}, "incomplete conversation history"},
		{"missing final assistant", []provider.Message{user, assistant, result("a"), result("b")}, "incomplete conversation history"},
		{"out of order", []provider.Message{user, assistant, result("b")}, "unmatched historical tool result"},
		{"duplicate id", []provider.Message{user, duplicate}, "invalid or duplicate assistant tool call"},
		{"non-object arguments", []provider.Message{user, badArgs}, "invalid or duplicate assistant tool call"},
		{"inactive payload", []provider.Message{user, badPayload}, "invalid historical content payload"},
		{"assistant first", []provider.Message{stop}, "invalid conversation message order"},
		{"empty user", []provider.Message{provider.UserMessage(" "), stop}, "invalid historical user message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := protocol.ValidateHistory(tc.messages)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

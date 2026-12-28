package journal

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
)

func TestJournalReopensCompletedResponse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()

	message := provider.Message{
		Role: provider.RoleAssistant,
		Content: []provider.ContentBlock{
			{Kind: provider.ContentText, Text: "I'll read the notes."},
			{Kind: provider.ContentToolCall, Call: provider.ToolCall{
				ID: "call1", Name: "read", ArgumentsJSON: `{"path":"notes.txt"}`,
			}},
			{Kind: provider.ContentText, Text: "Then I'll summarize them."},
		},
	}
	r := Record{
		FormatVersion: 2, RecordID: "response1", SessionID: "s1", TaskID: "t1",
		AgentID: "a1", Kind: KindCompletedResponse, Response: &message,
	}
	for _, tc := range []struct {
		name   string
		change func(*Record)
	}{
		{"missing response", func(r *Record) { r.Response = nil }},
		{"operation ID", func(r *Record) { r.OperationID = "op1" }},
		{"extra input", func(r *Record) { r.Input = &Input{Text: "prompt"} }},
		{"user response", func(r *Record) {
			m := provider.UserMessage("prompt")
			r.Response = &m
		}},
		{"reasoning", func(r *Record) {
			r.Response = &provider.Message{
				Role:    provider.RoleAssistant,
				Content: []provider.ContentBlock{{Kind: provider.ContentReasoning, Text: "private"}},
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := r
			tc.change(&invalid)
			if err := j.Append(invalid); err == nil {
				t.Fatal("invalid response record was accepted")
			}
		})
	}

	if err := j.Append(r); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	got, err := reopened.lookupRecord("response1")
	if err != nil || got.Kind != KindCompletedResponse || got.Sequence != 1 || got.Response == nil ||
		got.Response.Role != message.Role || !slices.Equal(got.Response.Content, message.Content) {
		t.Fatalf("lookup completed response = %+v, %v, want original message as first record", got, err)
	}
	if len(reopened.operations) != 0 {
		t.Fatalf("response created operation state: %v", reopened.operations)
	}
}

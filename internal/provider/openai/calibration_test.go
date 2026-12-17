package openai_test

import (
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
)

func TestWireAppendProofRejectsChangedPrefixOrSettings(t *testing.T) {
	p, err := openai.New(openai.Config{Model: "test", APIKey: "test"})
	if err != nil {
		t.Fatal(err)
	}
	tools := []provider.ToolDefinition{{Name: "read", ParametersJSON: "{}"}}
	first, err := p.Prepare(provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("original")}, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		prompt string
		tools  []provider.ToolDefinition
		want   bool
	}{
		{"original", tools, true},
		{"replaced", tools, false},
		{"original", []provider.ToolDefinition{{Name: "read", ParametersJSON: `{"x":1}`}}, false},
	} {
		next, err := p.Prepare(provider.CompletionRequest{Messages: []provider.Message{
			provider.UserMessage(tc.prompt),
			{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: "answer"}}},
			provider.UserMessage("next"),
		}, Tools: tc.tools})
		if err != nil {
			t.Fatal(err)
		}
		delta, ok := next.(provider.AppendOnlyPrepared).AddedInputBytes(first)
		if ok != tc.want || (ok && delta != next.WireBytes()-first.WireBytes()+64) {
			t.Fatalf("proof=%v delta=%d want=%v", ok, delta, tc.want)
		}
	}
}

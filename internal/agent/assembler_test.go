package agent

import (
	"errors"
	"reflect"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
)

func TestA013_AssembleInterleavedCalls(t *testing.T) {
	var a responseAssembler
	events := []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "Inspect "},
		{Type: provider.EventTextDelta, Text: "files"},
		{Type: provider.EventToolCallStart, CallID: "a", Name: "read"},
		{Type: provider.EventToolArgumentsDelta, CallID: "a", Text: `{"pa`},
		{Type: provider.EventToolCallStart, CallID: "b", Name: "read"},
		{Type: provider.EventToolArgumentsDelta, CallID: "b", Text: `{"path":"b.go"}`},
		{Type: provider.EventToolCallEnd, CallID: "b"},
		{Type: provider.EventTextDelta, Text: " next"},
		{Type: provider.EventToolArgumentsDelta, CallID: "a", Text: `th":"a.go"}`},
		{Type: provider.EventToolCallEnd, CallID: "a"},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls, Usage: provider.Usage{Known: true, InputTokens: 12, OutputTokens: 7}},
	}
	for _, e := range events {
		if err := a.Accept(e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := a.Finish()
	if err != nil {
		t.Fatal(err)
	}
	want := modelResponse{
		Message: provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
			{Kind: provider.ContentText, Text: "Inspect files"},
			{Kind: provider.ContentToolCall, Call: provider.ToolCall{ID: "a", Name: "read", ArgumentsJSON: `{"path":"a.go"}`}},
			{Kind: provider.ContentToolCall, Call: provider.ToolCall{ID: "b", Name: "read", ArgumentsJSON: `{"path":"b.go"}`}},
			{Kind: provider.ContentText, Text: " next"},
		}},
		FinishReason: provider.FinishToolCalls,
		Usage:        provider.Usage{Known: true, InputTokens: 12, OutputTokens: 7},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("response = %#v; want %#v", got, want)
	}
}

func TestA014_RejectInvalidStreams(t *testing.T) {
	start := provider.StreamEvent{Type: provider.EventToolCallStart, CallID: "a", Name: "read"}
	args := provider.StreamEvent{Type: provider.EventToolArgumentsDelta, CallID: "a", Text: "{}"}
	end := provider.StreamEvent{Type: provider.EventToolCallEnd, CallID: "a"}
	done := provider.StreamEvent{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls}
	stop := provider.StreamEvent{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}
	tests := []struct {
		name   string
		events []provider.StreamEvent
		want   error
	}{
		{"missing completion", []provider.StreamEvent{start, args, end}, ErrIncompleteResponse},
		{"missing call start", []provider.StreamEvent{args}, ErrInvalidEvent},
		{"duplicate call", []provider.StreamEvent{start, args, end, start}, ErrInvalidEvent},
		{"unfinished call", []provider.StreamEvent{start, args, done}, ErrInvalidEvent},
		{"missing call end", []provider.StreamEvent{start, args}, ErrIncompleteResponse},
		{"invalid JSON", []provider.StreamEvent{start, {Type: provider.EventToolArgumentsDelta, CallID: "a", Text: "{"}, end}, ErrInvalidEvent},
		{"not object", []provider.StreamEvent{start, {Type: provider.EventToolArgumentsDelta, CallID: "a", Text: "[]"}, end}, ErrInvalidEvent},
		{"argument after end", []provider.StreamEvent{start, args, end, args}, ErrInvalidEvent},
		{"duplicate end", []provider.StreamEvent{start, args, end, end}, ErrInvalidEvent},
		{"wrong finish reason", []provider.StreamEvent{start, args, end, stop}, ErrInvalidEvent},
		{"no calls", []provider.StreamEvent{done}, ErrInvalidEvent},
		{"event after completion", []provider.StreamEvent{stop, {Type: provider.EventTextDelta, Text: "late"}}, ErrInvalidEvent},
		{"duplicate completion", []provider.StreamEvent{stop, stop}, ErrInvalidEvent},
		{"truncated", []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishLength}}, ErrIncompleteResponse},
		{"truncated pending call", []provider.StreamEvent{start, {Type: provider.EventResponseCompleted, FinishReason: provider.FinishLength}}, ErrIncompleteResponse},
		{"filtered", []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishContentFilter}}, ErrIncompleteResponse},
		{"unknown reason", []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: "other"}}, ErrInvalidEvent},
		{"empty call ID", []provider.StreamEvent{{Type: provider.EventToolCallStart, Name: "read"}}, ErrInvalidEvent},
		{"empty tool name", []provider.StreamEvent{{Type: provider.EventToolCallStart, CallID: "a"}}, ErrInvalidEvent},
		{"invalid usage", []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop, Usage: provider.Usage{Known: true, InputTokens: -1}}}, ErrInvalidEvent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var a responseAssembler
			var err error
			for _, e := range tt.events {
				if err = a.Accept(e); err != nil {
					break
				}
			}
			if err == nil {
				_, err = a.Finish()
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v; want %v", err, tt.want)
			}
			got, err := a.Finish()
			if err == nil || !reflect.DeepEqual(got, modelResponse{}) {
				t.Fatal("invalid response must never expose executable calls")
			}
		})
	}
}

func TestA015_EmptyCompletedResponse(t *testing.T) {
	var a responseAssembler
	if err := a.Accept(provider.StreamEvent{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}); err != nil {
		t.Fatal(err)
	}
	got, err := a.Finish()
	if err != nil || got.Message.Role != provider.RoleAssistant || len(got.Message.Content) != 0 || got.FinishReason != provider.FinishStop || got.Usage.Known {
		t.Fatalf("response=%#v err=%v", got, err)
	}
}

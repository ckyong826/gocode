package scripted_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
)

func toolRequest() provider.CompletionRequest {
	return provider.CompletionRequest{
		Messages: []provider.Message{
			{Role: provider.RoleUser, Content: []provider.ContentBlock{
				{Kind: provider.ContentText, Text: "Read main.go"},
			}},
			{Role: provider.RoleAssistant, Content: []provider.ContentBlock{
				{Kind: provider.ContentText, Text: "Inspecting"},
				{Kind: provider.ContentToolCall, Call: provider.ToolCall{ID: "call-1", Name: "read", ArgumentsJSON: `{"path":"main.go"}`}},
			}},
			{Role: provider.RoleTool, Content: []provider.ContentBlock{
				{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: "call-1", Content: "package main"}},
			}},
		},
		Tools: []provider.ToolDefinition{
			{Name: "read", Description: "Read a file", ParametersJSON: `{"type":"object"}`},
		},
	}
}

func TestP016_RequestSnapshot(t *testing.T) {
	req := toolRequest()
	p := scripted.NewSequence(scripted.Turn{Want: req})
	req.Messages[0].Content[0].Text = "changed"
	req.Messages[1].Content[1].Call.ID = "changed"
	req.Messages[2].Content[0].Result.Content = "changed"
	req.Messages[2].Role = provider.RoleUser
	req.Tools[0].ParametersJSON = "{}"
	s, err := p.Stream(context.Background(), toolRequest())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestP017_RequestComparison(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*provider.CompletionRequest)
	}{
		{"message order", func(r *provider.CompletionRequest) {
			r.Messages[0], r.Messages[1] = r.Messages[1], r.Messages[0]
		}},
		{"content order", func(r *provider.CompletionRequest) {
			c := r.Messages[1].Content
			c[0], c[1] = c[1], c[0]
		}},
		{"call ID", func(r *provider.CompletionRequest) {
			r.Messages[1].Content[1].Call.ID = "other"
		}},
		{"result correlation", func(r *provider.CompletionRequest) {
			r.Messages[2].Content[0].Result.CallID = "other"
		}},
		{"result failure", func(r *provider.CompletionRequest) {
			r.Messages[2].Content[0].Result.IsError = true
		}},
		{"tool schema", func(r *provider.CompletionRequest) {
			r.Tools[0].ParametersJSON = "{}"
		}},
		{"exact JSON text", func(r *provider.CompletionRequest) {
			r.Messages[1].Content[1].Call.ArgumentsJSON = `{ "path": "main.go" }`
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := scripted.NewSequence(scripted.Turn{Want: toolRequest()})
			req := toolRequest()
			tt.mutate(&req)
			s, err := p.Stream(context.Background(), req)
			if s != nil || !errors.Is(err, scripted.ErrRequestMismatch) {
				t.Fatal("request mismatch was not detected")
			}
			if !errors.Is(p.Verify(), scripted.ErrRequestMismatch) {
				t.Fatal("mismatch must remain sticky")
			}
		})
	}
}

func TestP018_NilAndEmptyCollections(t *testing.T) {
	p := scripted.NewSequence(scripted.Turn{Want: provider.CompletionRequest{
		Messages: []provider.Message{{Role: provider.RoleAssistant}},
	}})
	s, err := p.Stream(context.Background(), provider.CompletionRequest{
		Messages: []provider.Message{{Role: provider.RoleAssistant, Content: []provider.ContentBlock{}}},
		Tools:    []provider.ToolDefinition{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestP019_CorrelatedMultiRequest(t *testing.T) {
	first := toolRequest()
	first.Messages = first.Messages[:1]
	second := toolRequest()
	p := scripted.NewSequence(
		scripted.Turn{Want: first},
		scripted.Turn{Want: second, Events: []provider.StreamEvent{{Type: provider.EventTextDelta, Text: "Read completed"}}},
	)
	for _, req := range []provider.CompletionRequest{first, second} {
		s, err := p.Stream(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		for s.Next() {
			_ = s.Event()
		}
		if err := s.Err(); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Verify(); err != nil {
		t.Fatal(err)
	}
}

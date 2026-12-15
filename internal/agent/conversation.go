package agent

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
)

const DefaultContextBytes = 2 << 20

type ConversationInput struct {
	History         []provider.Message
	Instructions    string
	Prompt          string
	MaxContextBytes int
}

type ConversationResult struct {
	Messages     []provider.Message
	Usage        provider.Usage // Last reported model interaction; not cumulative.
	ContextBytes int            // Last request size, or completed conversation size on success.
}

// RunConversation returns only coherent, completed history. On failure the
// caller retains the previous history; filesystem side effects may remain.
func (a *Agent) RunConversation(ctx context.Context, input ConversationInput, emit func(AgentEvent)) (ConversationResult, error) {
	return a.RunConversationWithEvents(ctx, input, func(_ context.Context, e AgentEvent) {
		if emit != nil {
			emit(e)
		}
	})
}

// RunConversationWithEvents exposes the effective run context to a synchronous
// event sink, allowing backpressure to stop at the agent's own runtime deadline.
// Terminal events are still emitted even when that context is done.
func (a *Agent) RunConversationWithEvents(ctx context.Context, input ConversationInput, emit func(context.Context, AgentEvent)) (ConversationResult, error) {
	var result ConversationResult
	err := a.run(ctx, input.Prompt, emit, nil, &input, &result)
	if err != nil {
		result.Messages = nil
	}
	return result, err
}

// ValidateHistory is retained for callers of the original agent API.
// Historical validation is shared with durable session storage.
func ValidateHistory(messages []provider.Message) error {
	return protocol.ValidateHistory(messages)
}

func cloneMessages(messages []provider.Message) []provider.Message {
	result := slices.Clone(messages)
	for i := range result {
		result[i].Content = slices.Clone(result[i].Content)
	}
	return result
}

// conversationRequest is the canonical normalized request construction.
func (a *Agent) conversationRequest(input ConversationInput, includePrompt bool) provider.CompletionRequest {
	req := provider.CompletionRequest{}
	if input.Instructions != "" {
		req.Messages = append(req.Messages, provider.Message{Role: provider.RoleSystem, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: input.Instructions}}})
	}
	req.Messages = append(req.Messages, cloneMessages(input.History)...)
	if includePrompt {
		req.Messages = append(req.Messages, provider.UserMessage(input.Prompt))
	}
	if a.executor != nil {
		req.Tools = a.executor.Definitions()
	}
	return req
}

func measureRequest(req provider.CompletionRequest) (int, error) {
	data, err := json.Marshal(req)
	return len(data), err
}

// requestSizer reuses exact JSON sizes only for a verified unchanged prefix.
// Keep an independent snapshot of the counted messages and tool definitions:
// comparing slice identity or message count alone cannot detect replacement.
type requestSizer struct {
	total    int
	messages []provider.Message
	tools    []provider.ToolDefinition
}

func (s *requestSizer) Size(req provider.CompletionRequest) (int, error) {
	n := len(req.Messages)
	count := len(s.messages)
	// A nonempty prefix has JSON array framing already. Empty and nil slices
	// serialize differently, so use a full measurement in either empty case.
	if count == 0 || n < count ||
		!reflect.DeepEqual(s.messages, req.Messages[:count]) ||
		!reflect.DeepEqual(s.tools, req.Tools) {
		size, err := measureRequest(req)
		if err != nil {
			return 0, err
		}
		s.total = size
		s.messages = cloneMessages(req.Messages)
		s.tools = slices.Clone(req.Tools)
		return size, nil
	}

	// Compute the increment before updating the snapshot. If measurement fails,
	// the previously counted prefix remains authoritative.
	total := s.total
	for _, msg := range req.Messages[count:] {
		msgBytes, err := json.Marshal(msg)
		if err != nil {
			return 0, err
		}
		total += 1 + len(msgBytes)
	}
	s.messages = append(s.messages, cloneMessages(req.Messages[count:])...)
	s.total = total
	return total, nil
}

// MeasureConversation reports normalized bytes without executing requests or
// tools. An empty prompt measures retained context before new input.
func (a *Agent) MeasureConversation(input ConversationInput) (int, error) {
	return measureRequest(a.conversationRequest(input, input.Prompt != ""))
}

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"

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

// ValidateHistory accepts completed user turns with ordered tool results.
// Historical calls are data for the provider, never executable requests.
func ValidateHistory(messages []provider.Message) error {
	want := provider.RoleUser
	seen := make(map[string]bool)
	var pending []string
	for _, m := range messages {
		if m.Role != want {
			return errors.New("invalid conversation message order")
		}
		for _, block := range m.Content {
			if !validContentBlock(block) {
				return errors.New("invalid historical content payload")
			}
		}
		switch m.Role {
		case provider.RoleUser:
			if len(m.Content) != 1 || m.Content[0].Kind != provider.ContentText || strings.TrimSpace(m.Content[0].Text) == "" {
				return errors.New("invalid historical user message")
			}
			want = provider.RoleAssistant
		case provider.RoleAssistant:
			for _, b := range m.Content {
				switch b.Kind {
				case provider.ContentText, provider.ContentReasoning:
				case provider.ContentToolCall:
					if strings.TrimSpace(b.Call.ID) == "" || strings.TrimSpace(b.Call.Name) == "" || seen[b.Call.ID] ||
						!strings.HasPrefix(strings.TrimSpace(b.Call.ArgumentsJSON), "{") || !json.Valid([]byte(b.Call.ArgumentsJSON)) {
						return errors.New("invalid historical tool call")
					}
					seen[b.Call.ID] = true
					pending = append(pending, b.Call.ID)
				default:
					return errors.New("invalid historical assistant content")
				}
			}
			want = provider.RoleUser
			if len(pending) > 0 {
				want = provider.RoleTool
			}
		case provider.RoleTool:
			if len(m.Content) != 1 || m.Content[0].Kind != provider.ContentToolResult || m.Content[0].Result.CallID != pending[0] {
				return errors.New("unmatched historical tool result")
			}
			pending = pending[1:]
			if len(pending) == 0 {
				want = provider.RoleAssistant
			}
		}
	}
	if want != provider.RoleUser {
		return errors.New("incomplete conversation history")
	}
	return nil
}

func cloneMessages(messages []provider.Message) []provider.Message {
	result := slices.Clone(messages)
	for i := range result {
		result[i].Content = slices.Clone(result[i].Content)
	}
	return result
}

// The tag determines which payload is populated. Inactive payloads must be zero.
func validContentBlock(b provider.ContentBlock) bool {
	switch b.Kind {
	case provider.ContentText, provider.ContentReasoning:
		return b.Call == (provider.ToolCall{}) && b.Result == (provider.ToolResult{})
	case provider.ContentToolCall:
		return b.Text == "" && b.Result == (provider.ToolResult{})
	case provider.ContentToolResult:
		return b.Text == "" && b.Call == (provider.ToolCall{})
	default:
		return false
	}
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

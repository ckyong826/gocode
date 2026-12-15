package openai

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/ckyong826/gocode/internal/provider"
)

type function struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type wireTool struct {
	Type     string   `json:"type"`
	Function function `json:"function"`
}

type wireCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type wireMessage struct {
	Role             provider.Role `json:"role"`
	Content          *string       `json:"content,omitempty"`
	ToolCalls        []wireCall    `json:"tool_calls,omitempty"`
	ToolCallID       string        `json:"tool_call_id,omitempty"`
	ReasoningContent *string       `json:"reasoning_content,omitempty"`
}

func encodeRequest(dialect Dialect, model string, maxCompletionTokens int, req provider.CompletionRequest, thinking bool) ([]byte, error) {
	if len(req.Messages) == 0 {
		return nil, errors.New("model request requires messages")
	}
	// Bound input before allocating encoded JSON, then enforce the exact
	// serialized byte cap (escaping can expand input).
	size := len(model)
	for _, m := range req.Messages {
		size += len(m.Role) + 32
		if size > maxRequestBytes {
			return nil, provider.ErrRequestLimit
		}
		for _, b := range m.Content {
			size += len(b.Text) + len(b.Call.ID) + len(b.Call.Name) + len(b.Call.ArgumentsJSON) + len(b.Result.CallID) + len(b.Result.Content) + 64
			if size > maxRequestBytes {
				return nil, provider.ErrRequestLimit
			}
		}
	}
	for _, d := range req.Tools {
		size += len(d.Name) + len(d.Description) + len(d.ParametersJSON) + 64
		if size > maxRequestBytes {
			return nil, provider.ErrRequestLimit
		}
	}
	wire := struct {
		Model               string          `json:"model"`
		Messages            []wireMessage   `json:"messages"`
		Tools               []wireTool      `json:"tools,omitempty"`
		Stream              bool            `json:"stream"`
		MaxCompletionTokens int             `json:"max_completion_tokens,omitempty"`
		MaxTokens           int             `json:"max_tokens,omitempty"`
		Thinking            json.RawMessage `json:"thinking,omitempty"`
		StreamOptions       struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}{Model: model, Stream: true}
	if dialect == DialectDeepSeek {
		wire.MaxTokens = maxCompletionTokens
		wire.Thinking = json.RawMessage(`{"type":"disabled"}`)
		if thinking {
			wire.Thinking = json.RawMessage(`{"type":"enabled"}`)
		}
	} else {
		wire.MaxCompletionTokens = maxCompletionTokens
	}
	wire.StreamOptions.IncludeUsage = true
	lastUser := -1
	toolTurn := false
	for i, m := range req.Messages {
		if m.Role == provider.RoleUser {
			if thinking && toolTurn {
				return nil, errors.New("synthetic user message cannot close an unfinished reasoning turn")
			}
			lastUser = i
		}
		if m.Role == provider.RoleAssistant {
			toolTurn = false
			for _, b := range m.Content {
				toolTurn = toolTurn || b.Kind == provider.ContentToolCall
			}
		}
	}
	for i, m := range req.Messages {
		w := wireMessage{Role: m.Role}
		var text, reasoning strings.Builder
		switch m.Role {
		case provider.RoleSystem, provider.RoleUser, provider.RoleAssistant, provider.RoleTool:
		default:
			return nil, errors.New("unsupported message role")
		}
		for _, block := range m.Content {
			switch block.Kind {
			case provider.ContentText:
				if m.Role == provider.RoleTool {
					return nil, errors.New("invalid tool message content")
				}
				text.WriteString(block.Text)
			case provider.ContentReasoning:
				if m.Role != provider.RoleAssistant {
					return nil, errors.New("invalid reasoning content role")
				}
				reasoning.WriteString(block.Text)
			case provider.ContentToolCall:
				if m.Role != provider.RoleAssistant || block.Call.ID == "" || block.Call.Name == "" || !objectJSON(block.Call.ArgumentsJSON) {
					return nil, errors.New("invalid assistant tool call")
				}
				c := wireCall{ID: block.Call.ID, Type: "function"}
				c.Function.Name, c.Function.Arguments = block.Call.Name, block.Call.ArgumentsJSON
				w.ToolCalls = append(w.ToolCalls, c)
			case provider.ContentToolResult:
				if m.Role != provider.RoleTool || block.Result.CallID == "" {
					return nil, errors.New("invalid tool result")
				}
				content := block.Result.Content
				if block.Result.IsError {
					content = "Tool error: " + content
				}
				wire.Messages = append(wire.Messages, wireMessage{Role: m.Role, Content: &content, ToolCallID: block.Result.CallID})
			default:
				return nil, errors.New("unsupported message content")
			}
		}
		if m.Role == provider.RoleTool {
			if len(m.Content) == 0 {
				return nil, errors.New("empty tool message")
			}
			continue
		}
		if thinking && m.Role == provider.RoleAssistant {
			// Only a tool call in the current user turn requires its original
			// reasoning. Completed earlier turns may lack reasoning.
			r := reasoning.String()
			if i > lastUser && len(w.ToolCalls) > 0 && r == "" {
				return nil, errors.New("thinking tool-call history lacks provider reasoning; start a new turn without replaying tools")
			}
			if r != "" {
				w.ReasoningContent = &r
			}
		}
		content := text.String()
		if content != "" || len(w.ToolCalls) == 0 {
			w.Content = &content
		}
		wire.Messages = append(wire.Messages, w)
	}
	for _, d := range req.Tools {
		if d.Name == "" || !objectJSON(d.ParametersJSON) {
			return nil, errors.New("invalid tool definition")
		}
		wire.Tools = append(wire.Tools, wireTool{Type: "function", Function: function{Name: d.Name, Description: d.Description, Parameters: json.RawMessage(d.ParametersJSON)}})
	}
	data, err := json.Marshal(wire)
	if err != nil {
		return nil, errors.New("cannot encode model request")
	}
	if len(data) > maxRequestBytes {
		return nil, provider.ErrRequestLimit
	}
	return data, nil
}

func objectJSON(raw string) bool {
	return strings.HasPrefix(strings.TrimSpace(raw), "{") && json.Valid([]byte(raw))
}

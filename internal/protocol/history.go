// Package protocol validates portable normalized conversation records.
package protocol

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/ckyong826/gocode/internal/provider"
)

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

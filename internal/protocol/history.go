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

// ValidateAssistant validates the normalized assistant payload before it can
// alter the active projection. The supplied seen set is read-only.
func ValidateAssistant(m provider.Message, seen map[string]bool) error {
	if m.Role != provider.RoleAssistant {
		return errors.New("invalid assistant role")
	}
	local := make(map[string]bool)
	for _, b := range m.Content {
		if !validContentBlock(b) {
			return errors.New("invalid assistant content payload")
		}
		switch b.Kind {
		case provider.ContentText, provider.ContentReasoning:
		case provider.ContentToolCall:
			if strings.TrimSpace(b.Call.ID) == "" || strings.TrimSpace(b.Call.Name) == "" ||
				seen[b.Call.ID] || local[b.Call.ID] ||
				!strings.HasPrefix(strings.TrimSpace(b.Call.ArgumentsJSON), "{") || !json.Valid([]byte(b.Call.ArgumentsJSON)) {
				return errors.New("invalid or duplicate assistant tool call")
			}
			local[b.Call.ID] = true
		default:
			return errors.New("invalid assistant content")
		}
	}
	return nil
}

// ValidateRequestMessages validates tool groups at the adapter boundary too.
// A request may end at a user prompt or a fully resolved tool group, but a
// user/system message or another assistant cannot interrupt pending results.
// Consecutive ordinary user messages remain supported by legacy direct calls.
func ValidateRequestMessages(messages []provider.Message) error {
	seen := make(map[string]bool)
	var pending []string
	continuation := false
	started := false
	for _, m := range messages {
		for _, b := range m.Content {
			if !validContentBlock(b) {
				return errors.New("invalid request content payload")
			}
		}
		switch m.Role {
		case provider.RoleSystem, provider.RoleUser:
			if len(pending) != 0 || continuation {
				return errors.New("synthetic message cannot close an unfinished tool turn")
			}
			if m.Role == provider.RoleSystem && started {
				return errors.New("system message after conversation start")
			}
			for _, b := range m.Content {
				if b.Kind != provider.ContentText {
					return errors.New("invalid instruction or user payload")
				}
			}
			started = started || m.Role == provider.RoleUser
		case provider.RoleAssistant:
			if !started || len(pending) != 0 {
				return errors.New("assistant before user or unresolved tool results")
			}
			if err := ValidateAssistant(m, seen); err != nil {
				return err
			}
			for _, b := range m.Content {
				if b.Kind == provider.ContentToolCall {
					seen[b.Call.ID] = true
					pending = append(pending, b.Call.ID)
				}
			}
			continuation = len(pending) != 0
		case provider.RoleTool:
			if len(m.Content) == 0 {
				return errors.New("empty tool result")
			}
			for _, b := range m.Content {
				if b.Kind != provider.ContentToolResult || len(pending) == 0 || b.Result.CallID != pending[0] {
					return errors.New("unmatched or out-of-order tool result")
				}
				pending = pending[1:]
			}
		default:
			return errors.New("unsupported request role")
		}
	}
	if len(pending) != 0 || !started {
		return errors.New("incomplete request tool group or missing user")
	}
	return nil
}

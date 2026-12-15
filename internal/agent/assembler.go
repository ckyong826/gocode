package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ckyong826/gocode/internal/provider"
)

var ErrIncompleteResponse = errors.Join(errors.New("incomplete model response"), &provider.Failure{Kind: provider.FailureIncomplete, Message: "model response did not complete"})

type modelResponse struct {
	Message      provider.Message
	FinishReason provider.FinishReason
	Usage        provider.Usage
}

// Each block owns its buffer; pointers avoid copying a live strings.Builder.
// Tool blocks are placed in start order, independent of their end order.
type assemblyBlock struct {
	kind   provider.ContentKind
	id     string
	name   string
	buffer strings.Builder
	ended  bool
}

// responseAssembler is single-use and single-consumer. Its zero value is ready
// to accept one normalized response. Errors are sticky; no partial message is
// returned on failure. Transport and cleanup remain runModel's responsibility.
type responseAssembler struct {
	blocks    []*assemblyBlock
	calls     map[string]*assemblyBlock
	openCalls int
	completed bool
	reason    provider.FinishReason
	usage     provider.Usage
	failure   error
}

func (a *responseAssembler) reject(cause error, detail string) error {
	a.failure = fmt.Errorf("%w: %s", cause, detail)
	return a.failure
}

func (a *responseAssembler) Accept(e provider.StreamEvent) error {
	if a.failure != nil {
		return a.failure
	}
	if a.completed {
		return a.reject(ErrInvalidEvent, "event after completion")
	}
	// Validate the tagged payload without including untrusted content in errors.
	expected := provider.StreamEvent{Type: e.Type}
	switch e.Type {
	case provider.EventTextDelta, provider.EventReasoningDelta:
		expected.Text = e.Text
	case provider.EventToolCallStart:
		expected.CallID, expected.Name = e.CallID, e.Name
	case provider.EventToolArgumentsDelta:
		expected.CallID, expected.Text = e.CallID, e.Text
	case provider.EventToolCallEnd:
		expected.CallID = e.CallID
	case provider.EventResponseCompleted:
		expected.FinishReason, expected.Usage = e.FinishReason, e.Usage
	default:
		return a.reject(ErrInvalidEvent, "unknown event type")
	}
	if e != expected {
		return a.reject(ErrInvalidEvent, "unexpected event fields")
	}

	switch e.Type {
	case provider.EventTextDelta, provider.EventReasoningDelta:
		if e.Text == "" {
			return nil
		}
		kind := provider.ContentText
		if e.Type == provider.EventReasoningDelta {
			kind = provider.ContentReasoning
		}
		n := len(a.blocks)
		if n == 0 || a.blocks[n-1].kind != kind {
			a.blocks = append(a.blocks, &assemblyBlock{kind: kind})
		}
		a.blocks[len(a.blocks)-1].buffer.WriteString(e.Text)
	case provider.EventToolCallStart:
		if strings.TrimSpace(e.CallID) == "" || strings.TrimSpace(e.Name) == "" || a.calls[e.CallID] != nil {
			return a.reject(ErrInvalidEvent, "invalid or duplicate tool start")
		}
		if a.calls == nil {
			a.calls = make(map[string]*assemblyBlock)
		}
		block := &assemblyBlock{kind: provider.ContentToolCall, id: e.CallID, name: e.Name}
		a.calls[e.CallID] = block
		a.blocks = append(a.blocks, block)
		a.openCalls++
	case provider.EventToolArgumentsDelta, provider.EventToolCallEnd:
		block := a.calls[e.CallID]
		if block == nil || block.ended {
			return a.reject(ErrInvalidEvent, "event for absent or closed tool call")
		}
		if e.Type == provider.EventToolArgumentsDelta {
			block.buffer.WriteString(e.Text)
			return nil
		}
		raw := strings.TrimSpace(block.buffer.String())
		if !strings.HasPrefix(raw, "{") || !utf8.ValidString(raw) || !json.Valid([]byte(raw)) {
			return a.reject(ErrInvalidEvent, "tool arguments must be a complete JSON object")
		}
		block.ended = true
		a.openCalls--
	case provider.EventResponseCompleted:
		switch e.FinishReason {
		case provider.FinishLength, provider.FinishContentFilter:
			return a.reject(ErrIncompleteResponse, "response truncated or filtered")
		case provider.FinishStop, provider.FinishToolCalls:
		default:
			return a.reject(ErrInvalidEvent, "unknown finish reason")
		}
		if a.openCalls != 0 || (e.FinishReason == provider.FinishToolCalls) != (len(a.calls) != 0) {
			return a.reject(ErrInvalidEvent, "finish reason inconsistent with tool calls")
		}
		if !e.Usage.Valid() {
			return a.reject(ErrInvalidEvent, "invalid usage")
		}
		a.completed, a.reason, a.usage = true, e.FinishReason, e.Usage
	}
	return nil
}

// Finish must be called only after clean iterator exhaustion. It validates the
// explicit completion marker; EOF alone does not constitute a model response.
func (a *responseAssembler) Finish() (modelResponse, error) {
	if a.failure != nil {
		return modelResponse{}, a.failure
	}
	if !a.completed {
		return modelResponse{}, a.reject(ErrIncompleteResponse, "missing completion")
	}
	message := provider.Message{Role: provider.RoleAssistant}
	for _, block := range a.blocks {
		content := provider.ContentBlock{Kind: block.kind}
		if block.kind == provider.ContentText || block.kind == provider.ContentReasoning {
			content.Text = block.buffer.String()
		} else {
			content.Call = provider.ToolCall{ID: block.id, Name: block.name, ArgumentsJSON: block.buffer.String()}
		}
		message.Content = append(message.Content, content)
	}
	return modelResponse{Message: message, FinishReason: a.reason, Usage: a.usage}, nil
}

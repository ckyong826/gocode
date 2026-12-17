package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/ckyong826/gocode/internal/provider"
)

const maxFrameBytes = 1 << 20
const maxWireBytes = 16 << 20
const maxFrames = 100000

type callState struct {
	id   string
	name string
}

type stream struct {
	ctx     context.Context
	body    io.ReadCloser
	scanner *bufio.Scanner

	pending      []provider.StreamEvent
	pendingIdx   int
	current      provider.StreamEvent
	frameBuf     bytes.Buffer
	calls        map[int]callState
	ids          map[string]bool
	order        []int
	reason       provider.FinishReason
	usage        provider.Usage
	bytes        int
	frames       int
	done         bool
	exhausted    bool
	closed       bool
	err          error
	closeErr     error
	thinking     bool
	hasReasoning bool
}

var _ provider.Stream = (*stream)(nil)

func newStream(ctx context.Context, body io.ReadCloser, thinking bool) *stream {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), maxFrameBytes)
	return &stream{ctx: ctx, body: body, scanner: scanner, calls: make(map[int]callState), ids: make(map[string]bool), thinking: thinking}
}

func (s *stream) Next() bool {
	if s.closed || s.exhausted || s.err != nil {
		return false
	}
	for {
		if err := s.ctx.Err(); err != nil {
			s.err = err
			return false
		}
		if s.pendingIdx < len(s.pending) {
			s.current = s.pending[s.pendingIdx]
			s.pendingIdx++
			if s.pendingIdx == len(s.pending) {
				s.pending = s.pending[:0]
				s.pendingIdx = 0
			}
			return true
		}
		if s.done {
			s.exhausted = true
			return false
		}
		data, err := s.frame()
		if err != nil {
			s.err = err
			return false
		}
		if err := s.accept(data); err != nil {
			s.pending = nil
			s.err = err
			return false
		}
	}
}

func (s *stream) Event() provider.StreamEvent { return s.current }
func (s *stream) Err() error                  { return s.err }
func (s *stream) Close() error {
	if !s.closed {
		s.closed = true
		s.pending = nil
		if err := s.body.Close(); err != nil {
			s.closeErr = errors.New("model stream close failed")
		}
	}
	return s.closeErr
}

// SSE data lines are joined with newline. Blank lines dispatch an event;
// comments and other SSE fields do not contribute to its payload.
func (s *stream) frame() (string, error) {
	s.frameBuf.Reset()
	hasData := false
	for s.scanner.Scan() {
		line := s.scanner.Bytes()
		s.bytes += len(line) + 1
		if s.bytes > maxWireBytes {
			return "", ErrProtocol
		}
		if len(line) == 0 {
			if hasData {
				s.frames++
				if s.frames > maxFrames {
					return "", ErrProtocol
				}
				return s.frameBuf.String(), nil
			}
			continue
		}
		colon := bytes.IndexByte(line, ':')
		var field []byte
		var value []byte
		if colon >= 0 {
			field = line[:colon]
			value = line[colon+1:]
		} else {
			field = line
		}
		if !bytes.Equal(field, []byte("data")) {
			continue
		}
		value = bytes.TrimPrefix(value, []byte(" "))
		if hasData {
			s.frameBuf.WriteByte('\n')
		}
		if s.frameBuf.Len()+len(value) > maxFrameBytes {
			return "", ErrProtocol
		}
		s.frameBuf.Write(value)
		hasData = true
	}
	if err := s.ctx.Err(); err != nil {
		return "", err
	}
	// A scanner size violation is a malformed/oversized protocol frame,
	// not a retryable interrupted transport.
	if errors.Is(s.scanner.Err(), bufio.ErrTooLong) {
		return "", ErrProtocol
	}
	// EOF or a transport read failure without [DONE] is incomplete. Keep
	// the legacy sentinel, but do not expose raw transport error details.
	return "", errors.Join(ErrProtocol, &provider.Failure{
		Kind: provider.FailureIncomplete, Message: "model stream ended before completion",
	})
}

type chunk struct {
	Error   json.RawMessage `json:"error"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Role             string `json:"role"`
			Content          string `json:"content"`
			Refusal          string `json:"refusal"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason provider.FinishReason `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		Prompt     *int64 `json:"prompt_tokens"`
		Completion *int64 `json:"completion_tokens"`
	} `json:"usage"`
}

func (s *stream) accept(data string) error {
	if data == "[DONE]" {
		if s.reason == "" {
			return errors.Join(ErrProtocol, &provider.Failure{
				Kind: provider.FailureIncomplete, Message: "model stream ended without a finish reason",
			})
		}
		if s.thinking && s.reason == provider.FinishToolCalls && !s.hasReasoning {
			return ErrProtocol
		}
		s.pending = append(s.pending, provider.StreamEvent{Type: provider.EventResponseCompleted, FinishReason: s.reason, Usage: s.usage})
		// [DONE] is the protocol EOF; do not wait for the HTTP connection
		// to close. Caller still owns and checks Close.
		s.done = true
		return nil
	}
	if !utf8.ValidString(data) {
		return ErrProtocol
	}
	var c chunk
	if err := json.Unmarshal([]byte(data), &c); err != nil || (len(c.Error) > 0 && string(c.Error) != "null") {
		return ErrProtocol
	}
	// OpenAI emits usage separately; DeepSeek attaches it to the final
	// choice chunk. Both normalize to the same completion event.
	if c.Usage != nil {
		finished := len(c.Choices) == 0 && s.reason != "" ||
			len(c.Choices) == 1 && s.reason == "" && c.Choices[0].FinishReason != ""
		if !finished || s.usage.Known || c.Usage.Prompt == nil || c.Usage.Completion == nil ||
			*c.Usage.Prompt < 0 || *c.Usage.Completion < 0 {
			return ErrProtocol
		}
		s.usage = provider.Usage{Known: true, InputTokens: *c.Usage.Prompt, OutputTokens: *c.Usage.Completion}
	}
	if len(c.Choices) == 0 && c.Usage != nil {
		return nil
	}
	if len(c.Choices) != 1 || c.Choices[0].Index != 0 || s.reason != "" {
		return ErrProtocol
	}
	choice := c.Choices[0]
	delta := choice.Delta
	if (delta.Role != "" && delta.Role != "assistant") || (!s.thinking && delta.ReasoningContent != "") {
		return ErrProtocol
	}
	if delta.ReasoningContent != "" {
		s.hasReasoning = true
		s.pending = append(s.pending, provider.StreamEvent{Type: provider.EventReasoningDelta, Text: delta.ReasoningContent})
	}
	if delta.Refusal != "" {
		s.pending = append(s.pending, provider.StreamEvent{Type: provider.EventTextDelta, Text: delta.Refusal})
	}
	if delta.Content != "" {
		s.pending = append(s.pending, provider.StreamEvent{Type: provider.EventTextDelta, Text: delta.Content})
	}
	for _, call := range delta.ToolCalls {
		if call.Index == nil || *call.Index < 0 || *call.Index >= 1024 || (call.Type != "" && call.Type != "function") {
			return ErrProtocol
		}
		index := *call.Index
		state, exists := s.calls[index]
		if !exists {
			if strings.TrimSpace(call.ID) == "" || strings.TrimSpace(call.Function.Name) == "" || s.ids[call.ID] {
				return ErrProtocol
			}
			state = callState{id: call.ID, name: call.Function.Name}
			s.calls[index] = state
			s.ids[state.id] = true
			s.order = append(s.order, index)
			s.pending = append(s.pending, provider.StreamEvent{Type: provider.EventToolCallStart, CallID: state.id, Name: state.name})
		} else if (call.ID != "" && call.ID != state.id) || (call.Function.Name != "" && call.Function.Name != state.name) {
			return ErrProtocol
		}
		if call.Function.Arguments != "" {
			s.pending = append(s.pending, provider.StreamEvent{Type: provider.EventToolArgumentsDelta, CallID: state.id, Text: call.Function.Arguments})
		}
	}
	switch choice.FinishReason {
	case "":
		return nil
	case provider.FinishToolCalls:
		if len(s.order) == 0 {
			return ErrProtocol
		}
		for _, index := range s.order {
			s.pending = append(s.pending, provider.StreamEvent{Type: provider.EventToolCallEnd, CallID: s.calls[index].id})
		}
	case provider.FinishStop:
		if len(s.order) != 0 {
			return ErrProtocol
		}
	case provider.FinishLength, provider.FinishContentFilter:
	default:
		return ErrProtocol
	}
	s.reason = choice.FinishReason
	return nil
}

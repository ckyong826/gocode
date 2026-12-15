package agent

import (
	"context"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
)

const DefaultContextBytes = contextengine.DefaultBytes

type ConversationInput struct {
	History          []provider.Message
	SessionID        string
	Instructions     string
	Prompt           string
	MaxContextBytes  int
	MaxContextTokens int  // Zero uses the conservative model profile.
	AllowRemoteCount bool // Opt-in to a provider count endpoint.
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

func (a *Agent) contextInput(input ConversationInput) contextengine.Input {
	var tools []provider.ToolDefinition
	if a.executor != nil {
		tools = a.executor.Definitions()
	}
	return contextengine.Input{History: input.History, SessionID: input.SessionID, Instructions: input.Instructions, Prompt: input.Prompt, Tools: tools, MaxBytes: input.MaxContextBytes, TokenCap: input.MaxContextTokens, AllowRemoteCount: input.AllowRemoteCount}
}

// Keep existing parity benchmarks on the production sizing implementation.
type requestSizer = contextengine.Sizer

func measureRequest(req provider.CompletionRequest) (int, error) { return contextengine.Measure(req) }

// MeasureConversation is diagnostic only; it never authorizes a dispatch.
func (a *Agent) MeasureConversation(input ConversationInput) (int, error) {
	return contextengine.Measure(contextengine.Build(a.contextInput(input), input.Prompt != ""))
}

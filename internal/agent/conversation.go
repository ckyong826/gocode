package agent

import (
	"context"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

const DefaultContextBytes = contextengine.DefaultBytes

type ConversationInput struct {
	History             []provider.Message
	SessionID           string
	SummaryTaskID       string
	Instructions        string
	Prompt              string
	MaxContextBytes     int
	MaxContextTokens    int  // Zero uses the conservative model profile.
	AllowRemoteCount    bool // Opt-in to a provider count endpoint.
	TaskID              string
	AgentID             string
	BudgetJournal       *journal.Journal
	AgentJournal        *journal.Journal
	MemoryPool          *journal.MemoryPool
	OffloadThreshold    int
	OffloadPreviewBytes int
	AllowHandover       bool
	VerifyCompaction    bool
}

type ConversationResult struct {
	Messages     []provider.Message
	Usage        provider.Usage                     // Last reported model interaction; not cumulative.
	ContextBytes int                                // Last request size, or completed conversation size on success.
	Diagnostics  contextengine.ReductionDiagnostics // Latest context floor, headroom, and reduction diagnostics.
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

func (a *Agent) contextInput(input ConversationInput) contextengine.Input {
	var tools []provider.ToolDefinition
	if a.executor != nil {
		tools = a.executor.Definitions()
	}
	// Remote counting has no separate durable reservation yet.
	return contextengine.Input{
		History:             input.History,
		SessionID:           input.SessionID,
		SummaryTaskID:       input.SummaryTaskID,
		TaskID:              input.TaskID,
		AgentID:             input.AgentID,
		Instructions:        input.Instructions,
		Prompt:              input.Prompt,
		Tools:               tools,
		MaxBytes:            input.MaxContextBytes,
		TokenCap:            input.MaxContextTokens,
		AllowRemoteCount:    input.AllowRemoteCount && input.BudgetJournal == nil,
		AgentJournal:        input.AgentJournal,
		BudgetJournal:       input.BudgetJournal,
		MemoryPool:          input.MemoryPool,
		OffloadThreshold:    input.OffloadThreshold,
		OffloadPreviewBytes: input.OffloadPreviewBytes,
		AllowHandover:       input.AllowHandover,
		VerifyCompaction:    input.VerifyCompaction,
	}
}

// MeasureConversation is diagnostic only; it never authorizes a dispatch.
func (a *Agent) MeasureConversation(input ConversationInput) (int, error) {
	return contextengine.Measure(contextengine.Build(a.contextInput(input), input.Prompt != ""))
}

// InspectContext returns current context budget, floor, headroom, and durable
// reduction diagnostics for /context without dispatching a model request.
func (a *Agent) InspectContext(input ConversationInput) (contextengine.ReductionDiagnostics, error) {
	in := a.contextInput(input)
	in.HistoryOnly = input.Prompt == ""
	eng, err := contextengine.New(in, a.provider)
	if err != nil {
		return contextengine.ReductionDiagnostics{}, err
	}
	return eng.Diagnostics(), nil
}

// Compact executes one manual L2 compaction episode with optional focus text
// and returns the durable outcome and updated reduction diagnostics.
func (a *Agent) Compact(ctx context.Context, input ConversationInput, focus string) (contextengine.CompactionOutcome, contextengine.ReductionDiagnostics, error) {
	in := a.contextInput(input)
	in.HistoryOnly = input.Prompt == ""
	eng, err := contextengine.New(in, a.provider)
	if err != nil {
		return contextengine.CompactionOutcome{}, contextengine.ReductionDiagnostics{}, err
	}
	outcome, err := eng.Compact(ctx, contextengine.CompactionRequest{
		Origin:         journal.CompactionManual,
		Focus:          focus,
		VerifySemantic: input.VerifyCompaction,
	})
	return outcome, eng.Diagnostics(), err
}

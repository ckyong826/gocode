package agent

import (
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
)

// EventType describes activity at the agent boundary, independently of the
// provider protocol or the persisted diagnostic trace.
type EventType string

const (
	RunStarted      EventType = "run.started"
	TextDelta       EventType = "text.delta"
	ReasoningDelta  EventType = "reasoning.delta"
	ModelStarted    EventType = "model.started"
	ModelCompleted  EventType = "model.completed"
	RunCompleted    EventType = "run.completed"
	RunFailed       EventType = "run.failed"
	RunCancelled    EventType = "run.cancelled"
	RunLimitReached EventType = "run.limit_reached"
	ToolRequested   EventType = "tool.requested"
	ToolCompleted   EventType = "tool.completed"
	ToolOutputDelta EventType = "tool.output_delta"
	ModelUsage      EventType = "model.usage"
	ContextMeasured EventType = "context.measured"
	ContextReduced  EventType = "context.reduced"
	ContextWarning  EventType = "context.warning"
)

// AgentEvent callbacks are serialized, including during shell pipe writes.
// Text belongs to text/reasoning deltas; Call/Result to tool request/completion;
// Output belongs to ToolOutputDelta and is transient. Events may
// contain sensitive content and are not the metadata-only diagnostic trace.
// Terminal failures are returned by Run, not stored in the event.
type AgentEvent struct {
	Type              EventType
	Text              string
	Call              provider.ToolCall
	Result            tool.Outcome
	Output            tool.OutputDelta
	Usage             provider.Usage
	ContextBytes      int
	ContextTokens     int
	ContextTokenLimit int
}

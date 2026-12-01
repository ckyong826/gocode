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
	ModelUsage      EventType = "model.usage"
	ContextMeasured EventType = "context.measured"
)

// AgentEvent is delivered synchronously to the caller. Text is populated only
// for TextDelta; Call/Result belong to ToolRequested/ToolCompleted. Events may
// contain sensitive content and are not the metadata-only diagnostic trace.
// Terminal failures are returned by Run, not stored in the event.
type AgentEvent struct {
	Type         EventType
	Text         string
	Call         provider.ToolCall
	Result       tool.Outcome
	Usage        provider.Usage
	ContextBytes int
}

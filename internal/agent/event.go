package agent

// EventType describes activity at the agent boundary, independently of the
// provider protocol or the persisted diagnostic trace.
type EventType string

const (
	RunStarted   EventType = "run.started"
	TextDelta    EventType = "text.delta"
	RunCompleted EventType = "run.completed"
	RunFailed    EventType = "run.failed"
	RunCancelled EventType = "run.cancelled"
)

// AgentEvent is delivered synchronously to the caller. Text is populated only
// for TextDelta; terminal failures are returned by Run, not stored in the event.
type AgentEvent struct {
	Type EventType
	Text string
}

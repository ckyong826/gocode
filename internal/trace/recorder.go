// Package trace records metadata-only diagnostic events for an agent run.
package trace

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"time"
)

type EventType string

const (
	RunStarted      EventType = "run.started"
	ModelStarted    EventType = "model.started"
	ModelDelta      EventType = "model.delta"
	ModelCompleted  EventType = "model.completed"
	ToolRequested   EventType = "tool.requested"
	ToolCompleted   EventType = "tool.completed"
	RunCompleted    EventType = "run.completed"
	RunFailed       EventType = "run.failed"
	RunCancelled    EventType = "run.cancelled"
	RunLimitReached EventType = "run.limit_reached"
)

type Status string

const (
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusDenied    Status = "denied"
	StatusCancelled Status = "cancelled"
)

var (
	ErrInvalidEvent = errors.New("invalid trace event metadata")
	ErrLifecycle    = errors.New("invalid trace run lifecycle")
	ErrInvalidSetup = errors.New("invalid trace recorder configuration")
)

// IDs must be opaque identifiers, never raw request data or credentials.
// The recorder has no fields for prompts, file contents, arguments or output.
var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type Event struct {
	Type     EventType `json:"event"`
	Turn     uint64    `json:"turn,omitempty"`
	CallID   string    `json:"call_id,omitempty"`
	Status   Status    `json:"status,omitempty"`
	ExitCode *int      `json:"exit_code,omitempty"`
}

type Record struct {
	Version   int       `json:"version"`
	RunID     string    `json:"run_id"`
	Sequence  uint64    `json:"seq"`
	Timestamp time.Time `json:"timestamp"`
	Event
}

// Recorder writes one JSONL trace for one run. It is intentionally synchronous
// and single-consumer. The caller owns the writer and its resource lifecycle.
type Recorder struct {
	writer   io.Writer
	runID    string
	sequence uint64
	started  bool
	terminal bool
	writeErr error
}

func NewRecorder(w io.Writer, runID string) (*Recorder, error) {
	if w == nil || !validID.MatchString(runID) {
		return nil, ErrInvalidSetup
	}
	return &Recorder{writer: w, runID: runID}, nil
}

func isTerminal(kind EventType) bool {
	switch kind {
	case RunCompleted, RunFailed, RunCancelled, RunLimitReached:
		return true
	default:
		return false
	}
}

func validEvent(event Event) bool {
	switch event.Type {
	case RunStarted, RunCompleted, RunFailed, RunCancelled, RunLimitReached:
		return event.Turn == 0 && event.CallID == "" && event.Status == "" && event.ExitCode == nil
	case ModelStarted, ModelDelta, ModelCompleted:
		return event.Turn > 0 && event.CallID == "" && event.Status == "" && event.ExitCode == nil
	case ToolRequested:
		return event.Turn > 0 && validID.MatchString(event.CallID) && event.Status == "" && event.ExitCode == nil
	case ToolCompleted:
		if event.Turn == 0 || !validID.MatchString(event.CallID) {
			return false
		}
		switch event.Status {
		case StatusSucceeded, StatusFailed, StatusDenied, StatusCancelled:
			return true
		}
	}
	return false
}

// Record validates metadata and the run boundary, assigns an ordered sequence,
// and writes one record. The agent remains responsible for accurate outcomes,
// turn/tool lifecycles and emitting a terminal event. Writer errors are sticky
// because a failed write may have left a partial record.
func (r *Recorder) Record(event Event) error {
	if r.writeErr != nil {
		return r.writeErr
	}
	if !validEvent(event) {
		return ErrInvalidEvent
	}
	if r.terminal || (!r.started && event.Type != RunStarted) ||
		(r.started && event.Type == RunStarted) {
		return ErrLifecycle
	}

	row := Record{
		Version: 1, RunID: r.runID, Sequence: r.sequence + 1,
		Timestamp: time.Now().UTC(), Event: event,
	}
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	n, err := r.writer.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		r.writeErr = err
		return err
	}
	r.sequence++
	r.started = true
	r.terminal = isTerminal(event.Type)
	return nil
}

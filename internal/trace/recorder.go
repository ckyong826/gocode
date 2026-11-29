// Package trace records metadata-only diagnostic events for an agent run.
package trace

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

// External call identifiers are only used for in-memory correlation. They are
// never written to diagnostic records, even if they look like credentials.
var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}// Package trace records metadata-only diagnostic events for an agent run.
package trace

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

)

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

	turn        uint64
	modelActive bool
	calls       map[string]callState
	callCount   uint64
	pending     uint64
}

type callState struct {
	id   string
	done bool
}

// NewRecorder generates an opaque run ID rather than accepting user data.
func NewRecorder(w io.Writer) (*Recorder, error) {
	if w == nil {
		return nil, ErrInvalidSetup
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	return &Recorder{writer: w, runID: hex.EncodeToString(id[:])}, nil
}

func (r *Recorder) RunID() string { return r.runID }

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

// Record validates the sequential model/tool lifecycle and writes one JSONL
// record. The agent remains responsible for truthful outcomes and emitting a
// terminal event. A failure/cancellation/limit may interrupt an active turn.
// Writer errors are sticky because a failed write may have left a partial record.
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

	// Validate and normalize metadata before writing. The raw call ID is
	// retained only in memory; the recorded value is generated locally.
	rawCallID := event.CallID
	switch event.Type {
	case ModelStarted:
		if r.modelActive || r.pending != 0 || event.Turn != r.turn+1 {
			return ErrLifecycle
		}
	case ModelDelta, ModelCompleted:
		if !r.modelActive || event.Turn != r.turn {
			return ErrLifecycle
		}
	case ToolRequested:
		if r.turn == 0 || r.modelActive || event.Turn != r.turn {
			return ErrLifecycle
		}
		if _, exists := r.calls[rawCallID]; exists {
			return ErrLifecycle
		}
		event.CallID = fmt.Sprintf("call-%d", r.callCount+1)
	case ToolCompleted:
		call, exists := r.calls[rawCallID]
		if !exists || call.done || event.Turn != r.turn || r.modelActive {
			return ErrLifecycle
		}
		event.CallID = call.id
	case RunCompleted:
		if r.modelActive || r.pending != 0 {
			return ErrLifecycle
		}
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
	switch event.Type {
	case ModelStarted:
		r.turn = event.Turn
		r.modelActive = true
		r.calls = make(map[string]callState)
	case ModelCompleted:
		r.modelActive = false
	case ToolRequested:
		r.calls[rawCallID] = callState{id: event.CallID}
		r.callCount++
		r.pending++
	case ToolCompleted:
		call := r.calls[rawCallID]
		call.done = true
		r.calls[rawCallID] = call
		r.pending--
	}
	r.sequence++
	r.started = true
	r.terminal = isTerminal(event.Type)
	return nil
}

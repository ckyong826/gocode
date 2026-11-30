package agent

import (
	"errors"
	"fmt"

	"github.com/ckyong826/gocode/internal/trace"
)

var ErrTrace = errors.New("agent trace failed")

func recordTrace(recorder *trace.Recorder, event trace.Event) error {
	if recorder == nil {
		return nil
	}
	if err := recorder.Record(event); err != nil {
		return fmt.Errorf("%w: %w", ErrTrace, err)
	}
	return nil
}

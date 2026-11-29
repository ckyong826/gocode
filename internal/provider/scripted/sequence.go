package scripted

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/ckyong826/gocode/internal/provider"
)

var (
	ErrRequestMismatch = errors.New("scripted request mismatch")
	ErrUnexpectedCall  = errors.New("unexpected scripted provider call")
	ErrUnconsumedTurns = errors.New("unconsumed scripted turns")
)

// Turn defines one expected model request and the corresponding response.
type Turn struct {
	Want    provider.CompletionRequest
	Events  []provider.StreamEvent
	OpenErr error
	EndErr  error
}

// Sequence is a strict, single-consumer scripted provider for sequential agent
// runs. Use a separate instance per test. It is not safe for concurrent use.
// Every Stream call must match the next expected request, even if its context
// is already cancelled. A matching pre-cancelled call does not consume a turn.
type Sequence struct {
	turns   []Turn
	next    int
	failure error
}

func NewSequence(turns ...Turn) *Sequence {
	copyTurns := slices.Clone(turns)
	for i := range copyTurns {
		copyTurns[i].Events = slices.Clone(copyTurns[i].Events)
	}
	return &Sequence{turns: copyTurns}
}

func (s *Sequence) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	if s.failure != nil {
		return nil, s.failure
	}
	if s.next >= len(s.turns) {
		s.failure = fmt.Errorf("%w: turn %d", ErrUnexpectedCall, s.next+1)
		return nil, s.failure
	}
	turn := s.turns[s.next]
	if !reflect.DeepEqual(req, turn.Want) {
		// Do not expose raw prompts in error messages.
		s.failure = fmt.Errorf("%w: turn %d", ErrRequestMismatch, s.next+1)
		return nil, s.failure
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.next++
	p := Provider{Events: turn.Events, OpenErr: turn.OpenErr, EndErr: turn.EndErr}
	return p.Stream(ctx, req)
}

// Verify checks that every expected turn was consumed and no unexpected or
// mismatched call was made (including pre-cancelled calls). It does not assert
// that each response was fully consumed.
func (s *Sequence) Verify() error {
	if s.failure != nil {
		return s.failure
	}
	if s.next != len(s.turns) {
		return fmt.Errorf("%w: %d remaining", ErrUnconsumedTurns, len(s.turns)-s.next)
	}
	return nil
}

var _ provider.Provider = (*Sequence)(nil)

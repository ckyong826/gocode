// Package scripted provides deterministic model responses for harness tests.
package scripted

import (
	"context"
	"slices"

	"github.com/ckyong826/gocode/internal/provider"
)

// Provider returns the same scripted response for each request. Configure it
// before use; request matching and multi-turn scripts are not supported yet.
type Provider struct {
	Events  []provider.StreamEvent
	OpenErr error
	EndErr  error
}

func (p *Provider) Stream(ctx context.Context, _ provider.CompletionRequest) (provider.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.OpenErr != nil {
		return nil, p.OpenErr
	}
	return &stream{ctx: ctx, events: slices.Clone(p.Events), index: -1, endErr: p.EndErr}, nil
}

type stream struct {
	ctx    context.Context
	events []provider.StreamEvent
	index  int
	done   bool
	endErr error
	err    error
}

func (s *stream) Next() bool {
	if s.done {
		return false
	}
	if err := s.ctx.Err(); err != nil {
		s.err = err
		s.done = true
		return false
	}
	if s.index+1 >= len(s.events) {
		s.err = s.endErr
		s.done = true
		return false
	}
	s.index++
	return true
}

func (s *stream) Event() provider.StreamEvent {
	return s.events[s.index]
}

func (s *stream) Err() error { return s.err }

func (s *stream) Close() error {
	s.done = true
	return nil
}

var _ provider.Provider = (*Provider)(nil)
var _ provider.Stream = (*stream)(nil)

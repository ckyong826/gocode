package contextengine_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
)

type countAdapter struct {
	scripted.Provider
	calls int
	err   error
}

func (a *countAdapter) Capabilities() provider.Capabilities {
	return provider.Capabilities{Window: 4096, Generation: 128, CanCount: true}
}

func (a *countAdapter) Prepare(provider.CompletionRequest) (provider.Prepared, error) {
	return &countCandidate{adapter: a}, nil
}

type countCandidate struct {
	adapter *countAdapter
}

func (c *countCandidate) WireBytes() int { return 2000 }
func (c *countCandidate) Send(context.Context) (provider.Stream, error) {
	return nil, errors.New("unexpected dispatch")
}

func (c *countCandidate) Count(context.Context) (int, error) {
	c.adapter.calls++
	return 400, c.adapter.err
}

func TestOptionalCountRequiresOptInAndFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name    string
		optIn   bool
		failure bool
		calls   int
		admit   bool
	}{
		{"disabled", false, false, 0, false},
		{"exact", true, false, 1, true},
		{"failed", true, true, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &countAdapter{}
			if tc.failure {
				a.err = errors.New("count unavailable")
			}
			e, err := contextengine.New(contextengine.Input{Prompt: "test", TokenCap: 1024, AllowRemoteCount: tc.optIn}, a)
			if err != nil {
				t.Fatal(err)
			}
			_, err = e.Prepare(context.Background())
			if (err == nil) != tc.admit || a.calls != tc.calls {
				t.Fatalf("admission=%v count calls=%d", err, a.calls)
			}
		})
	}
}

package evaluation

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
)

func TestE115_SpendReservationBeforeRequest(t *testing.T) {
	p := &scripted.Provider{OpenErr: errors.New("provider unavailable")}
	gate := &SpendGate{Provider: p, CapMicros: 10, PerRequestMicros: 6}
	if _, err := gate.Stream(context.Background(), provider.CompletionRequest{}); !errors.Is(err, p.OpenErr) {
		t.Fatal(err)
	}
	if _, err := gate.Stream(context.Background(), provider.CompletionRequest{}); !errors.Is(err, ErrSpendLimit) {
		t.Fatal("over-budget request was not rejected")
	}
	if gate.Requests != 1 || gate.ReservedMicros != 6 {
		t.Fatal("failed request reservation was refunded or overcharged")
	}
}

func TestE116_NamedTestRequired(t *testing.T) {
	for _, tc := range []struct {
		data string
		exit int
		want CheckResult
	}{
		{`{"Action":"pass","Package":"fixture"}`, 0, CheckResult{}},
		{"{\"Action\":\"run\",\"Test\":\"TestAcceptance\"}\n{\"Action\":\"pass\",\"Test\":\"TestAcceptance\"}\n{\"Action\":\"pass\",\"Package\":\"fixture\"}", 0, CheckResult{Passed: true}},
		{"{\"Action\":\"run\",\"Test\":\"TestAcceptance\"}\n{\"Action\":\"fail\",\"Test\":\"TestAcceptance\"}\n{\"Action\":\"fail\",\"Package\":\"fixture\"}", 1, CheckResult{Failed: true}},
	} {
		got, err := parseTestResult(tc.data, "TestAcceptance", tc.exit)
		if err != nil || got != tc.want {
			t.Fatalf("got %#v, want %#v: %v", got, tc.want, err)
		}
	}
}

type oversizedWireProvider struct {
	scripted.Provider
	prepares, sends int
}

func (p *oversizedWireProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{Window: 128000, Generation: 4096}
}

func (p *oversizedWireProvider) Prepare(provider.CompletionRequest) (provider.Prepared, error) {
	p.prepares++
	return &oversizedWire{owner: p}, nil
}

type oversizedWire struct {
	owner *oversizedWireProvider
}

func (p *oversizedWire) WireBytes() int { return contextengine.MaxWireBytes + 1 }
func (p *oversizedWire) Send(context.Context) (provider.Stream, error) {
	p.owner.sends++
	return nil, errors.New("unexpected dispatch")
}

func TestSpendGatePreservesWireAdmissionBeforeReservation(t *testing.T) {
	p := &oversizedWireProvider{}
	gate := &SpendGate{Provider: p, CapMicros: 10, PerRequestMicros: 6}
	err := agent.New(gate).Run(context.Background(), "inspect", nil)
	var limit *agent.LimitError
	if !errors.As(err, &limit) || limit.Reason != agent.LimitProviderBytes {
		t.Fatalf("expected wire rejection, got %v", err)
	}
	if p.prepares != 1 || p.sends != 0 || gate.Requests != 0 || gate.ReservedMicros != 0 {
		t.Fatalf("preflight dispatched or charged: %+v %+v", p, gate)
	}
}

func TestSpendGateUnknownBudgetMatchesLegacyProvider(t *testing.T) {
	for _, p := range []provider.Provider{
		&scripted.Provider{},
		&SpendGate{Provider: &scripted.Provider{}, CapMicros: 10, PerRequestMicros: 1},
	} {
		e, err := contextengine.New(contextengine.Input{Prompt: strings.Repeat("x", 40000)}, p)
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.Prepare(context.Background())
		var limit *contextengine.Limit
		if !errors.As(err, &limit) || limit.Kind != "tokens" || limit.Bound != 32512 {
			t.Fatalf("%T: inconsistent fallback: %v", p, err)
		}
	}
}

package evaluation

import (
	"context"
	"errors"
	"testing"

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

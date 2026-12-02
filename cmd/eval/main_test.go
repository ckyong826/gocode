package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestEvalExplicitOptIn(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"--live", "--out", "unused"},
		{"--live", "--reference-control", "--out", "unused"},
		{"--live", "--model", "m", "--budget-micros", "10", "--request-reservation-micros", "11", "--out", "unused"},
	} {
		if err := execute(context.Background(), args, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted invalid execution flags: %v", args)
		}
	}
	var out bytes.Buffer
	if err := execute(context.Background(), []string{"--help"}, &out); err != nil || !strings.Contains(out.String(), "request-reservation-micros") {
		t.Fatalf("help failed: %v", err)
	}
}

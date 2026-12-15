package openai_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
)

func TestInterruptedStreamTypedAndCompatible(t *testing.T) {
	for _, payload := range []string{
		"data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n",
		"data: [DONE]\n\n",
	} {
		p := adapter(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, payload)
		})
		got, err := events(t, p, provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("x")}})
		if provider.Classify(err) != provider.FailureIncomplete || !errors.Is(err, openai.ErrProtocol) {
			t.Fatalf("wrong interrupted classification: %v", err)
		}
		if provider.Classify(errors.Join(err, context.Canceled)) != provider.FailureCancelled {
			t.Fatal("cancellation did not take precedence")
		}
		for _, ev := range got {
			if ev.Type == provider.EventResponseCompleted {
				t.Fatal("interrupted stream reported completion")
			}
		}
	}
}

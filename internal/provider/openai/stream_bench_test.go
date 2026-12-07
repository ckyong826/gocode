package openai

import (
	"io"
	"strings"
	"testing"
)

func BenchmarkStreamSSE(b *testing.B) {
	var payload strings.Builder
	for i := 0; i < 200; i++ {
		payload.WriteString("data: {\"choices\":[{\"delta\":{\"content\":\"token \"}}]}\n\n")
	}
	payload.WriteString("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	body := payload.String()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := newStream(b.Context(), io.NopCloser(strings.NewReader(body)), false)
		for s.Next() {
			_ = s.Event()
		}
		if err := s.Err(); err != nil {
			b.Fatal(err)
		}
		if err := s.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

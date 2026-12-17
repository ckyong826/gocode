package agent_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/tool"
)

// This fixture is copied unchanged to the pinned baseline by CI. No network
// or model credentials are needed. Setup and assertions are outside timing.
type phase2ABenchmarkProvider struct {
	calls int
	name  string
	args  string
}

func (p *phase2ABenchmarkProvider) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	p.calls++
	last := req.Messages[len(req.Messages)-1]
	events := []provider.StreamEvent{
		{Type: provider.EventTextDelta, Text: "done"},
		{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
	}
	// The baseline does not defer guidance. The candidate does, and the
	// simulated model replans only after seeing the correlated result.
	if p.calls == 1 || (p.calls == 2 && len(last.Content) > 0 && strings.Contains(last.Content[0].Result.Content, "Operation deferred")) {
		id := fmt.Sprint(p.calls)
		events = []provider.StreamEvent{
			{Type: provider.EventToolCallStart, CallID: id, Name: p.name},
			{Type: provider.EventToolArgumentsDelta, CallID: id, Text: p.args},
			{Type: provider.EventToolCallEnd, CallID: id},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishToolCalls},
		}
	}
	return (&scripted.Provider{Events: events}).Stream(ctx, req)
}

func BenchmarkPhase2A(b *testing.B) {
	for _, tc := range []struct {
		name string
		tool string
		args string
	}{
		{"B01SmallEdit", "edit", `{"path":"a.txt","old_text":"old","new_text":"new"}`},
		{"B02LargeRepo", "search", `{"path":".","query":"needle"}`},
		{"B14ScopedWrite", "write", `{"path":"nested/out.txt","content":"new"}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			root := b.TempDir()
			if err := os.Mkdir(filepath.Join(root, "nested"), 0700); err != nil {
				b.Fatal(err)
			}
			if tc.tool == "search" {
				for i := 0; i < 300; i++ {
					body := strings.Repeat("ordinary line\n", 100)
					if i == 0 {
						body += "needle\n"
					}
					if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("file%03d.txt", i)), []byte(body), 0600); err != nil {
						b.Fatal(err)
					}
				}
			}
			if tc.tool == "write" {
				if err := os.WriteFile(filepath.Join(root, "nested", "AGENTS.md"), []byte("Use the new content.\n"), 0600); err != nil {
					b.Fatal(err)
				}
			}
			reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{})
			if err != nil {
				b.Fatal(err)
			}
			exec, err := tool.NewExecutor(reg, tool.ModeFullAccess, nil)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			b.StopTimer()
			totalCalls := 0
			for i := 0; i < b.N; i++ {
				if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("old"), 0600); err != nil {
					b.Fatal(err)
				}
				p := &phase2ABenchmarkProvider{name: tc.tool, args: tc.args}
				a, err := agent.NewWithTools(p, exec, agent.Limits{})
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				res, err := a.RunConversation(context.Background(), agent.ConversationInput{Prompt: "Perform the fixture task."}, nil)
				b.StopTimer()
				if err != nil || len(res.Messages) == 0 {
					b.Fatalf("fixture failed: %v", err)
				}
				totalCalls += p.calls
				switch tc.tool {
				case "edit", "write":
					path := "a.txt"
					if tc.tool == "write" {
						path = "nested/out.txt"
					}
					data, err := os.ReadFile(filepath.Join(root, path))
					if err != nil || string(data) != "new" {
						b.Fatalf("fixture mutation failed: %v %q", err, data)
					}
				case "search":
					found := false
					for _, m := range res.Messages {
						for _, c := range m.Content {
							found = found || strings.Contains(c.Result.Content, "needle")
						}
					}
					if !found {
						b.Fatal("fixture search missed evidence")
					}
				}
			}
			b.ReportMetric(float64(totalCalls)/float64(b.N), "model_calls/op")
		})
	}
}

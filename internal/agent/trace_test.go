package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/testutil"
	"github.com/ckyong826/gocode/internal/tool"
	"github.com/ckyong826/gocode/internal/trace"
)

func TestTR001_TraceLifecycleAndPrivacy(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"secret.txt": "private-file-content"})
	e := nativeLoopExecutor(t, root, tool.ModeDefault, nil)
	u := provider.UserMessage("private-user-prompt")
	c := provider.ToolCall{ID: "private-call-id", Name: "read", ArgumentsJSON: `{"path":"secret.txt"}`}
	p := scripted.NewSequence(
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{u}, Tools: e.Definitions()}, Events: callEvents(c)},
		scripted.Turn{Want: provider.CompletionRequest{Messages: []provider.Message{u, assistantCall(c), resultMessage(c.ID, "private-file-content", false)}, Tools: e.Definitions()}, Events: []provider.StreamEvent{
			{Type: provider.EventTextDelta, Text: "private-assistant-text"},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
		}},
	)
	a, err := agent.NewWithTools(p, e, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	var buffer bytes.Buffer
	rec, err := trace.NewRecorder(&buffer)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.RunWithTrace(context.Background(), "private-user-prompt", nil, rec); err != nil || p.Verify() != nil {
		t.Fatalf("error=%v script=%v", err, p.Verify())
	}
	for _, secret := range []string{"private-user-prompt", "private-file-content", "private-call-id", "private-assistant-text", "secret.txt"} {
		if strings.Contains(buffer.String(), secret) {
			t.Fatal("trace leaked content")
		}
	}
	var records []trace.Record
	d := json.NewDecoder(&buffer)
	for d.More() {
		var r trace.Record
		if err := d.Decode(&r); err != nil {
			t.Fatal(err)
		}
		records = append(records, r)
	}
	want := []trace.EventType{trace.RunStarted, trace.ModelStarted, trace.ModelDelta, trace.ModelDelta, trace.ModelDelta, trace.ModelCompleted, trace.ToolRequested, trace.ToolCompleted, trace.ModelStarted, trace.ModelDelta, trace.ModelCompleted, trace.RunCompleted}
	if len(records) != len(want) {
		t.Fatalf("records=%#v", records)
	}
	for i, r := range records {
		if r.Type != want[i] || r.Sequence != uint64(i+1) || r.RunID != rec.RunID() {
			t.Fatalf("record %d: %#v", i, r)
		}
	}
	if records[6].CallID != "call-1" || records[7].CallID != "call-1" || records[7].Status != trace.StatusSucceeded {
		t.Fatal("invalid tool trace correlation")
	}
}

type failingTrace struct {
	n      int
	failAt int
}

func (w *failingTrace) Write(p []byte) (int, error) {
	w.n++
	if w.n == w.failAt {
		return 0, errors.New("disk unavailable")
	}
	return len(p), nil
}

func TestTR002_TraceFailureStopsSideEffects(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
	e := nativeLoopExecutor(t, root, tool.ModeFullAccess, nil)
	c := provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
	for _, failAt := range []int{1, 3, 7} {
		p := &scripted.Provider{Events: callEvents(c)}
		a, err := agent.NewWithTools(p, e, agent.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		rec, err := trace.NewRecorder(&failingTrace{failAt: failAt})
		if err != nil {
			t.Fatal(err)
		}
		var terminal agent.EventType
		err = a.RunWithTrace(context.Background(), "write", func(e agent.AgentEvent) { terminal = e.Type }, rec)
		if !errors.Is(err, agent.ErrTrace) || terminal != agent.RunFailed {
			t.Fatalf("failAt=%d error=%v terminal=%s", failAt, err, terminal)
		}
		if data, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(data) != "old" {
			t.Fatal("trace failure allowed side effects")
		}
	}
}

func TestTR003_TerminalTraceFailure(t *testing.T) {
	p := &scripted.Provider{Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}}
	rec, err := trace.NewRecorder(&failingTrace{failAt: 4})
	if err != nil {
		t.Fatal(err)
	}
	var terminal agent.EventType
	err = agent.New(p).RunWithTrace(context.Background(), "x", func(e agent.AgentEvent) { terminal = e.Type }, rec)
	if !errors.Is(err, agent.ErrTrace) || terminal != agent.RunFailed {
		t.Fatalf("error=%v terminal=%s", err, terminal)
	}
}

func TestTR004_FailedAndCancelledTrace(t *testing.T) {
	for _, cancelRun := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		p := &scripted.Provider{Events: []provider.StreamEvent{{Type: provider.EventTextDelta, Text: "partial"}}}
		var buffer bytes.Buffer
		rec, err := trace.NewRecorder(&buffer)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		err = agent.New(p).RunWithTrace(ctx, "x", func(event agent.AgentEvent) {
			if cancelRun && event.Type == agent.TextDelta {
				cancel()
			}
		}, rec)
		cancel()
		want := trace.RunFailed
		if cancelRun {
			want = trace.RunCancelled
		}
		var last trace.Record
		for _, line := range strings.Split(strings.TrimSpace(buffer.String()), "\n") {
			if err := json.Unmarshal([]byte(line), &last); err != nil {
				t.Fatal(err)
			}
		}
		if err == nil || last.Type != want {
			t.Fatalf("error=%v terminal=%s want=%s", err, last.Type, want)
		}
	}
}

func TestTR005_TraceFailureAfterToolDoesNotRollback(t *testing.T) {
	root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
	e := nativeLoopExecutor(t, root, tool.ModeFullAccess, nil)
	c := provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
	p := scripted.NewSequence(scripted.Turn{
		Want:   provider.CompletionRequest{Messages: []provider.Message{provider.UserMessage("write")}, Tools: e.Definitions()},
		Events: callEvents(c),
	})
	a, err := agent.NewWithTools(p, e, agent.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := trace.NewRecorder(&failingTrace{failAt: 8})
	if err != nil {
		t.Fatal(err)
	}
	err = a.RunWithTrace(context.Background(), "write", nil, rec)
	if !errors.Is(err, agent.ErrTrace) || p.Verify() != nil {
		t.Fatalf("error=%v script=%v", err, p.Verify())
	}
	if data, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(data) != "new" {
		t.Fatal("trace failure must not pretend to roll back completed work")
	}
}

func TestTR006_DenialAndLimitMetadata(t *testing.T) {
	for _, limited := range []bool{false, true} {
		root := testutil.Workspace(t, map[string]string{"a.txt": "old"})
		e := nativeLoopExecutor(t, root, tool.ModeDefault, nil)
		c := provider.ToolCall{ID: "w", Name: "write", ArgumentsJSON: `{"path":"a.txt","content":"new"}`}
		u := provider.UserMessage("write")
		turns := []scripted.Turn{{Want: provider.CompletionRequest{Messages: []provider.Message{u}, Tools: e.Definitions()}, Events: callEvents(c)}}
		limits := agent.Limits{}
		if limited {
			limits.MaxModelTurns = 1
		} else {
			turns = append(turns, scripted.Turn{
				Want:   provider.CompletionRequest{Messages: []provider.Message{u, assistantCall(c), resultMessage(c.ID, "permission denied: approval required", true)}, Tools: e.Definitions()},
				Events: []provider.StreamEvent{{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}},
			})
		}
		p := scripted.NewSequence(turns...)
		a, err := agent.NewWithTools(p, e, limits)
		if err != nil {
			t.Fatal(err)
		}
		var buffer bytes.Buffer
		rec, err := trace.NewRecorder(&buffer)
		if err != nil {
			t.Fatal(err)
		}
		err = a.RunWithTrace(context.Background(), "write", nil, rec)
		if limited {
			if !errors.Is(err, agent.ErrRunLimit) || !strings.Contains(buffer.String(), "run.limit_reached") || strings.Contains(buffer.String(), "tool.requested") {
				t.Fatalf("limit trace error=%v", err)
			}
		} else if err != nil || !strings.Contains(buffer.String(), `"status":"denied"`) || !strings.Contains(buffer.String(), "run.completed") {
			t.Fatalf("denial trace error=%v", err)
		}
		if p.Verify() != nil {
			t.Fatal(p.Verify())
		}
		if data, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(data) != "old" {
			t.Fatal("denial or limit modified the file")
		}
	}
}

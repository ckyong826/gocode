package trace_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/trace"
)

func recorder(t *testing.T, w io.Writer) *trace.Recorder {
	t.Helper()
	r, err := trace.NewRecorder(w)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func record(t *testing.T, r *trace.Recorder, events ...trace.Event) {
	t.Helper()
	for _, event := range events {
		if err := r.Record(event); err != nil {
			t.Fatal(err)
		}
	}
}

func TestT001_OrderedJSONL(t *testing.T) {
	var out bytes.Buffer
	r := recorder(t, &out)
	want := []trace.Event{
		{Type: trace.RunStarted},
		{Type: trace.ModelStarted, Turn: 1},
		{Type: trace.ModelDelta, Turn: 1},
		{Type: trace.ModelCompleted, Turn: 1},
		{Type: trace.RunCompleted},
	}
	record(t, r, want...)

	dec := json.NewDecoder(&out)
	for i, event := range want {
		var row trace.Record
		if err := dec.Decode(&row); err != nil {
			t.Fatal(err)
		}
		if row.Version != 1 || row.RunID != r.RunID() || len(row.RunID) != 32 || row.Sequence != uint64(i+1) || row.Timestamp.IsZero() {
			t.Fatalf("invalid envelope: %+v", row)
		}
		if row.Event != event {
			t.Fatalf("event %d = %+v; want %+v", i, row.Event, event)
		}
	}
	var extra trace.Record
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("expected end of trace: %v", err)
	}
}

func TestT002_ToolCorrelation(t *testing.T) {
	var out bytes.Buffer
	r := recorder(t, &out)
	exit := 7
	record(t, r, trace.Event{Type: trace.RunStarted},
		trace.Event{Type: trace.ModelStarted, Turn: 1},
		trace.Event{Type: trace.ModelCompleted, Turn: 1},
		trace.Event{Type: trace.ToolRequested, Turn: 1, CallID: "provider-raw-id"},
		trace.Event{Type: trace.ToolCompleted, Turn: 1, CallID: "provider-raw-id", Status: trace.StatusFailed, ExitCode: &exit},
		trace.Event{Type: trace.RunFailed})
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var request, result trace.Record
	if err := json.Unmarshal([]byte(lines[3]), &request); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[4]), &result); err != nil {
		t.Fatal(err)
	}
	if request.CallID != result.CallID || result.CallID != "call-1" ||
		request.Turn != result.Turn || result.Status != trace.StatusFailed ||
		result.ExitCode == nil || *result.ExitCode != 7 {
		t.Fatalf("incorrect correlation: %+v %+v", request, result)
	}
}

func TestT003_RunLifecycle(t *testing.T) {
	for _, terminal := range []trace.EventType{trace.RunCompleted, trace.RunFailed, trace.RunCancelled, trace.RunLimitReached} {
		t.Run(string(terminal), func(t *testing.T) {
			var out bytes.Buffer
			r := recorder(t, &out)
			if err := r.Record(trace.Event{Type: terminal}); !errors.Is(err, trace.ErrLifecycle) {
				t.Fatalf("terminal before start: %v", err)
			}
			record(t, r, trace.Event{Type: trace.RunStarted})
			if err := r.Record(trace.Event{Type: trace.RunStarted}); !errors.Is(err, trace.ErrLifecycle) {
				t.Fatalf("duplicate start: %v", err)
			}
			record(t, r, trace.Event{Type: terminal})
			if err := r.Record(trace.Event{Type: terminal}); !errors.Is(err, trace.ErrLifecycle) {
				t.Fatalf("duplicate terminal: %v", err)
			}
			if err := r.Record(trace.Event{Type: trace.ModelStarted, Turn: 1}); !errors.Is(err, trace.ErrLifecycle) {
				t.Fatalf("event after terminal: %v", err)
			}
			if strings.Count(out.String(), "\n") != 2 {
				t.Fatalf("expected exactly two records: %s", out.String())
			}
		})
	}
}

func TestT004_MetadataOnly(t *testing.T) {
	var out bytes.Buffer
	r := recorder(t, &out)
	record(t, r, trace.Event{Type: trace.RunStarted})
	secret := "synthetic-secret-not-for-trace"
	err := r.Record(trace.Event{Type: trace.EventType(secret)})
	if !errors.Is(err, trace.ErrInvalidEvent) || strings.Contains(err.Error(), secret) {
		t.Fatalf("invalid event should be rejected without echoing payload")
	}
	record(t, r, trace.Event{Type: trace.ModelStarted, Turn: 1},
		trace.Event{Type: trace.ModelDelta, Turn: 1},
		trace.Event{Type: trace.ModelCompleted, Turn: 1},
		trace.Event{Type: trace.ToolRequested, Turn: 1, CallID: secret},
		trace.Event{Type: trace.ToolCompleted, Turn: 1, CallID: secret, Status: trace.StatusSucceeded},
		trace.Event{Type: trace.RunCompleted})
	if strings.Contains(out.String(), secret) {
		t.Fatal("unexpected secret in trace")
	}
	dec := json.NewDecoder(&out)
	for {
		var row map[string]json.RawMessage
		err := dec.Decode(&row)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		for key := range row {
			switch key {
			case "version", "run_id", "seq", "timestamp", "event", "turn", "call_id", "status", "exit_code":
			default:
				t.Fatalf("unexpected diagnostic field %q", key)
			}
		}
	}
}

type brokenWriter struct{ calls int }

func (w *brokenWriter) Write(p []byte) (int, error) {
	w.calls++
	return 0, io.ErrClosedPipe
}

func TestT005_WriterFailureIsSticky(t *testing.T) {
	w := &brokenWriter{}
	r := recorder(t, w)
	for i := 0; i < 2; i++ {
		if err := r.Record(trace.Event{Type: trace.RunStarted}); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("expected writer failure, got %v", err)
		}
	}
	if w.calls != 1 {
		t.Fatalf("unsafe retry of failed writer: %d writes", w.calls)
	}
}

func TestT006_InvalidMetadata(t *testing.T) {
	var out bytes.Buffer
	r := recorder(t, &out)
	record(t, r, trace.Event{Type: trace.RunStarted})
	for _, event := range []trace.Event{
		{Type: trace.ModelStarted},
		{Type: trace.ToolRequested, Turn: 1},
		{Type: trace.ToolCompleted, Turn: 1, CallID: "call-1"},
		{Type: trace.ToolRequested, Turn: 1, CallID: "invalid id"},
		{Type: trace.ModelDelta, Turn: 1, Status: trace.StatusFailed},
	} {
		if err := r.Record(event); !errors.Is(err, trace.ErrInvalidEvent) {
			t.Fatalf("expected invalid metadata error, got %v", err)
		}
	}
	record(t, r, trace.Event{Type: trace.RunCompleted})
	if strings.Count(out.String(), "\n") != 2 {
		t.Fatal("invalid events should not be written")
	}
}

func TestT007_NestedLifecycle(t *testing.T) {
	var out bytes.Buffer
	r := recorder(t, &out)
	record(t, r, trace.Event{Type: trace.RunStarted})
	reject := func(event trace.Event) {
		t.Helper()
		if err := r.Record(event); !errors.Is(err, trace.ErrLifecycle) {
			t.Fatalf("expected lifecycle rejection, got %v", err)
		}
	}
	reject(trace.Event{Type: trace.ModelDelta, Turn: 1})
	reject(trace.Event{Type: trace.ModelStarted, Turn: 2})
	record(t, r, trace.Event{Type: trace.ModelStarted, Turn: 1})
	reject(trace.Event{Type: trace.ModelStarted, Turn: 2})
	reject(trace.Event{Type: trace.ModelCompleted, Turn: 2})
	reject(trace.Event{Type: trace.RunCompleted})
	record(t, r, trace.Event{Type: trace.ModelCompleted, Turn: 1})
	reject(trace.Event{Type: trace.ToolCompleted, Turn: 1, CallID: "a", Status: trace.StatusSucceeded})
	record(t, r, trace.Event{Type: trace.ToolRequested, Turn: 1, CallID: "a"})
	reject(trace.Event{Type: trace.ToolRequested, Turn: 1, CallID: "a"})
	reject(trace.Event{Type: trace.ToolCompleted, Turn: 2, CallID: "a", Status: trace.StatusSucceeded})
	reject(trace.Event{Type: trace.RunCompleted})
	reject(trace.Event{Type: trace.ModelStarted, Turn: 2})
	record(t, r, trace.Event{Type: trace.ToolCompleted, Turn: 1, CallID: "a", Status: trace.StatusSucceeded})
	reject(trace.Event{Type: trace.ToolCompleted, Turn: 1, CallID: "a", Status: trace.StatusSucceeded})
	record(t, r, trace.Event{Type: trace.ModelStarted, Turn: 2},
		trace.Event{Type: trace.ModelCompleted, Turn: 2},
		trace.Event{Type: trace.RunCompleted})
}

func TestT008_InterruptedRun(t *testing.T) {
	for _, terminal := range []trace.EventType{trace.RunFailed, trace.RunCancelled, trace.RunLimitReached} {
		t.Run(string(terminal), func(t *testing.T) {
			var out bytes.Buffer
			r := recorder(t, &out)
			record(t, r, trace.Event{Type: trace.RunStarted},
				trace.Event{Type: trace.ModelStarted, Turn: 1},
				trace.Event{Type: terminal})
		})
	}
}

type shortWriter struct{ calls int }

func (w *shortWriter) Write(p []byte) (int, error) {
	w.calls++
	return len(p) - 1, nil
}

func TestT009_ShortWriteIsSticky(t *testing.T) {
	w := &shortWriter{}
	r := recorder(t, w)
	for i := 0; i < 2; i++ {
		if err := r.Record(trace.Event{Type: trace.RunStarted}); !errors.Is(err, io.ErrShortWrite) {
			t.Fatalf("expected short write, got %v", err)
		}
	}
	if w.calls != 1 {
		t.Fatalf("unsafe retry of partial write: %d writes", w.calls)
	}
}

func TestT010_CallIDsAcrossTurns(t *testing.T) {
	var out bytes.Buffer
	r := recorder(t, &out)
	record(t, r, trace.Event{Type: trace.RunStarted})
	for turn := uint64(1); turn <= 2; turn++ {
		record(t, r, trace.Event{Type: trace.ModelStarted, Turn: turn},
			trace.Event{Type: trace.ModelCompleted, Turn: turn},
			trace.Event{Type: trace.ToolRequested, Turn: turn, CallID: "same-raw-id"},
			trace.Event{Type: trace.ToolCompleted, Turn: turn, CallID: "same-raw-id", Status: trace.StatusSucceeded})
	}
	record(t, r, trace.Event{Type: trace.RunCompleted})
	dec := json.NewDecoder(&out)
	var got []string
	for {
		var row trace.Record
		err := dec.Decode(&row)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if row.CallID != "" {
			got = append(got, row.CallID)
		}
	}
	if strings.Join(got, ",") != "call-1,call-1,call-2,call-2" {
		t.Fatalf("incorrect cross-turn correlation: %v", got)
	}
}

func TestT011_InvalidEventsDoNotAdvanceSequence(t *testing.T) {
	var out bytes.Buffer
	r := recorder(t, &out)
	record(t, r, trace.Event{Type: trace.RunStarted})
	if err := r.Record(trace.Event{Type: trace.ModelStarted}); !errors.Is(err, trace.ErrInvalidEvent) {
		t.Fatalf("expected invalid metadata, got %v", err)
	}
	if err := r.Record(trace.Event{Type: trace.ModelStarted, Turn: 2}); !errors.Is(err, trace.ErrLifecycle) {
		t.Fatalf("expected invalid lifecycle, got %v", err)
	}
	record(t, r, trace.Event{Type: trace.ModelStarted, Turn: 1},
		trace.Event{Type: trace.ModelCompleted, Turn: 1},
		trace.Event{Type: trace.RunCompleted})
	dec := json.NewDecoder(&out)
	for seq := uint64(1); seq <= 4; seq++ {
		var row trace.Record
		if err := dec.Decode(&row); err != nil {
			t.Fatal(err)
		}
		if row.Sequence != seq {
			t.Fatalf("sequence = %d; want %d", row.Sequence, seq)
		}
	}
	var extra trace.Record
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("expected end of trace: %v", err)
	}
}

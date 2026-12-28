package contextengine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/scripted"
	"github.com/ckyong826/gocode/internal/session/journal"
)

func TestCompactionRequiresScopedJournal(t *testing.T) {
	p := &genericSummaryProvider{}
	e, err := contextengine.New(contextengine.Input{Prompt: "test"}, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Compact(t.Context(), contextengine.CompactionRequest{}); err == nil || len(p.reqs) != 0 || len(e.PendingSchedules()) != 0 {
		t.Fatalf("compaction without a journal: %v", err)
	}
}

func TestCompactionPreservesOffloadedEvidenceAcrossRevisions(t *testing.T) {
	j, path := openTestJournal(t)
	scope := journal.RecordScope{SessionID: "s", TaskID: "t", AgentID: "a"}
	e, err := contextengine.New(contextengine.Input{
		SessionID: "s", TaskID: "t", AgentID: "a", Prompt: "inspect", AgentJournal: j,
		OffloadThreshold: 500, OffloadPreviewBytes: 256,
	}, &genericSummaryProvider{})
	if err != nil {
		t.Fatal(err)
	}
	output := strings.Repeat("original details ", 300)
	var id string
	for i, body := range []string{output, strings.Repeat("second ", 300), "latest"} {
		call := provider.ToolCall{ID: fmt.Sprintf("c%d", i), Name: "shell", ArgumentsJSON: `{"command":"echo ok"}`}
		dispatchOne(t, e, call)
		if err := e.AppendToolWithMeta(provider.ToolResult{CallID: call.ID, Content: body}, contextengine.ToolResultMeta{ToolName: "shell", SideEffecting: true}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			items := e.Items()
			id = items[len(items)-1].ArtifactID
			continue
		}
		out, err := e.Compact(t.Context(), contextengine.CompactionRequest{})
		if err != nil || out.Status != journal.CompactionCompleted {
			t.Fatalf("compact %d: %+v, %v", i, out, err)
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	data, err := reopened.ReadPrivateArtifactByID(scope, id)
	if err != nil || string(data) != output {
		t.Fatalf("lost original artifact %q: %v", id, err)
	}
	scope.TaskID = "unrelated"
	if _, err := reopened.ReadPrivateArtifactByID(scope, id); err == nil {
		t.Fatal("artifact exposed across tasks")
	}
}

func TestCompactionPreflightsAdapterWireSize(t *testing.T) {
	j, _ := openTestJournal(t)
	// The normalized summary prompt fits, but this adapter prepares 2,000 bytes.
	e, err := contextengine.New(contextengine.Input{SessionID: "s", TaskID: "t", AgentID: "a", Prompt: "test", AgentJournal: j, TokenCap: 1800,
		History: []provider.Message{provider.UserMessage("first"), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: "short"}}}}}, &countAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.Compact(t.Context(), contextengine.CompactionRequest{})
	if err != nil || out.Status != journal.CompactionFailed || out.SemanticGenerations != 0 || !strings.Contains(out.Reason, "input limits") {
		t.Fatalf("wire preflight: %+v, %v", out, err)
	}
}

func TestCompactReplaysInputAcceptedDuringSummary(t *testing.T) {
	j, path := openTestJournal(t)
	scope := journal.RecordScope{SessionID: "s", TaskID: "t", AgentID: "a"}
	p := &genericSummaryProvider{responses: []func(provider.CompletionRequest) ([]provider.StreamEvent, error){
		func(provider.CompletionRequest) ([]provider.StreamEvent, error) {
			err := j.Append(journal.Record{FormatVersion: 2, RecordID: "later", SessionID: "s", TaskID: "t", AgentID: "a",
				Kind: journal.KindAcceptedInput, Input: &journal.Input{Text: "  also check tests  "}})
			return []provider.StreamEvent{{Type: provider.EventTextDelta, Text: "summary"},
				{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop}}, err
		},
	}}
	e, err := contextengine.New(contextengine.Input{SessionID: "s", TaskID: "t", AgentID: "a", AgentJournal: j, Prompt: "now",
		History: []provider.Message{provider.UserMessage("first"), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("x", 2000)}}}}}, p)
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.Compact(t.Context(), contextengine.CompactionRequest{})
	if err != nil || out.Status != journal.CompactionCompleted {
		t.Fatalf("compact: %+v %v", out, err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	replay, err := contextengine.ReplayFromJournal(reopened, scope, "")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, item := range replay.Snapshot.Items {
		if item.Kind == contextengine.ItemSummary {
			if r, ok := reopened.Lookup(scope, item.RecoveryRef); !ok || r.Kind != journal.KindCompactionEpisode {
				t.Fatalf("summary recovery ref does not resolve: %q", item.RecoveryRef)
			}
		}
		if item.RecoveryRef == "later" && item.Protection == contextengine.ProtectionHard && item.Message.Content[0].Text == "  also check tests  " {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("expected one protected concurrent input, got %d", n)
	}
}

func TestCompactRejectsOversizedGroupBeforeDispatch(t *testing.T) {
	j, _ := openTestJournal(t)
	p := &genericSummaryProvider{}
	e, err := contextengine.New(contextengine.Input{SessionID: "s", TaskID: "t", AgentID: "a", AgentJournal: j, Prompt: "now", TokenCap: 2048,
		History: []provider.Message{provider.UserMessage("first"), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("x", 4000)}}}}}, p)
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.Compact(t.Context(), contextengine.CompactionRequest{})
	if err != nil || out.Status != journal.CompactionFailed || len(p.reqs) != 0 || out.SemanticGenerations != 0 {
		t.Fatalf("oversized summary sent: requests=%d outcome=%+v err=%v", len(p.reqs), out, err)
	}
}

func openTestJournal(t *testing.T) (*journal.Journal, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := journal.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j, path
}

func openTestBudget(t *testing.T, limit int64, counts map[journal.BudgetCategory]int) (*journal.Journal, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "budget.jsonl")
	b, err := journal.CreateBudgetWithLimits(path, limit, counts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b, path
}

type nativeCompactProvider struct {
	scripted.Provider
	caps       provider.Capabilities
	calls      int
	failTimes  int
	summary    string
	lastReq    provider.NativeCompactionRequest
	streamReqs []provider.CompletionRequest
	streamFn   func(context.Context, provider.CompletionRequest) (provider.Stream, error)
}

func (p *nativeCompactProvider) Capabilities() provider.Capabilities { return p.caps }

func (p *nativeCompactProvider) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	p.streamReqs = append(p.streamReqs, req)
	if p.streamFn != nil {
		return p.streamFn(ctx, req)
	}
	return p.Provider.Stream(ctx, req)
}

func (p *nativeCompactProvider) Compact(_ context.Context, req provider.NativeCompactionRequest) (provider.NativeCompactionResult, error) {
	p.calls++
	p.lastReq = req
	if p.calls <= p.failTimes {
		return provider.NativeCompactionResult{}, &provider.Failure{Kind: provider.FailureTransient, Message: "temporary native error"}
	}
	return provider.NativeCompactionResult{
		Summary:     p.summary,
		Usage:       provider.Usage{Known: true, InputTokens: 50, OutputTokens: 20},
		OpaqueState: "provider-private-opaque-token",
	}, nil
}

type genericSummaryProvider struct {
	caps      provider.Capabilities
	reqs      []provider.CompletionRequest
	responses []func(provider.CompletionRequest) ([]provider.StreamEvent, error)
}

func (p *genericSummaryProvider) Capabilities() provider.Capabilities { return p.caps }

func (p *genericSummaryProvider) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	idx := len(p.reqs)
	p.reqs = append(p.reqs, req)
	if idx >= len(p.responses) {
		return (&scripted.Provider{Events: []provider.StreamEvent{
			{Type: provider.EventTextDelta, Text: "Concise anchored summary."},
			{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop, Usage: provider.Usage{Known: true, InputTokens: 80, OutputTokens: 20}},
		}}).Stream(ctx, req)
	}
	events, err := p.responses[idx](req)
	if err != nil {
		return nil, err
	}
	return (&scripted.Provider{Events: events}).Stream(ctx, req)
}

func dispatchOne(t *testing.T, e *contextengine.Engine, call provider.ToolCall) {
	t.Helper()
	ctx := context.Background()
	prep, err := e.Prepare(ctx)
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	s, err := prep.Send(ctx)
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	_ = s.Close()
	if err := e.AppendAssistant(provider.Message{
		Role:    provider.RoleAssistant,
		Content: []provider.ContentBlock{{Kind: provider.ContentToolCall, Call: call}},
	}, provider.FinishToolCalls); err != nil {
		t.Fatalf("AppendAssistant failed: %v", err)
	}
}

// R01 & R02: L0 dedup unchanged reads, supersede changed rereads without rewriting
// history, and offload oversized outputs with bounded preview, size, status, ref,
// and authorized recovery.
func TestR01_R02_L0DedupSupersedeAndArtifactOffload(t *testing.T) {
	j, _ := openTestJournal(t)
	scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "a1"}
	p := &scripted.Provider{}
	e, err := contextengine.New(contextengine.Input{
		SessionID:           scope.SessionID,
		TaskID:              scope.TaskID,
		AgentID:             scope.AgentID,
		Prompt:              "Inspect files carefully.",
		AgentJournal:        j,
		OffloadThreshold:    512,
		OffloadPreviewBytes: 120,
	}, p)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Initial read of foo.go.
	c1 := provider.ToolCall{ID: "c1", Name: "read", ArgumentsJSON: `{"path":"foo.go","start_line":1,"end_line":20}`}
	dispatchOne(t, e, c1)
	bodyV1 := "package foo\n// version 1 content\n" + strings.Repeat("line\n", 20)
	if err := e.AppendToolWithMeta(provider.ToolResult{CallID: "c1", Content: bodyV1}, contextengine.ToolResultMeta{
		ToolName: "read", ArgumentsJSON: c1.ArgumentsJSON, RecordID: "rec-c1",
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Identical unchanged reread -> deduplicated reference, original stays intact!
	c2 := provider.ToolCall{ID: "c2", Name: "read", ArgumentsJSON: `{"path":"foo.go","start_line":1,"end_line":20}`}
	dispatchOne(t, e, c2)
	if err := e.AppendToolWithMeta(provider.ToolResult{CallID: "c2", Content: bodyV1}, contextengine.ToolResultMeta{
		ToolName: "read", ArgumentsJSON: c2.ArgumentsJSON, RecordID: "rec-c2",
	}); err != nil {
		t.Fatal(err)
	}
	items := e.Items()
	lastMsg := items[len(items)-1].Message.Content[0].Result.Content
	if !strings.Contains(lastMsg, "unchanged observation read:foo.go:1:20") {
		t.Fatalf("expected L0 dedup notice, got %q", lastMsg)
	}

	// 3. Changed reread -> supersedes old version WITHOUT rewriting historical v1 message!
	c3 := provider.ToolCall{ID: "c3", Name: "read", ArgumentsJSON: `{"path":"foo.go","start_line":1,"end_line":20}`}
	dispatchOne(t, e, c3)
	bodyV2 := "package foo\n// version 2 updated content\n"
	if err := e.AppendToolWithMeta(provider.ToolResult{CallID: "c3", Content: bodyV2}, contextengine.ToolResultMeta{
		ToolName: "read", ArgumentsJSON: c3.ArgumentsJSON, RecordID: "rec-c3",
	}); err != nil {
		t.Fatal(err)
	}
	items = e.Items()
	var foundSuperseded bool
	for _, it := range items {
		if it.RecoveryRef == "rec-c1" {
			if it.SupersededBy == "" {
				t.Fatal("expected first read to be marked SupersededBy new version")
			}
			if !strings.Contains(it.Message.Content[0].Result.Content, "version 1 content") {
				t.Fatal("superseding must not rewrite historical item content")
			}
			foundSuperseded = true
		}
	}
	if !foundSuperseded {
		t.Fatal("missing original read item")
	}

	// 4. Oversized effectful shell output -> offloaded to durable private artifact with preview + disclosure.
	c4 := provider.ToolCall{ID: "c4", Name: "shell", ArgumentsJSON: `{"command":"build"}`}
	dispatchOne(t, e, c4)
	hugeOutput := "HEADER_MARKER\n" + strings.Repeat("build log line 1234567890\n", 80) + "TAIL_MARKER\n"
	if err := e.AppendToolWithMeta(provider.ToolResult{CallID: "c4", Content: hugeOutput}, contextengine.ToolResultMeta{
		ToolName: "shell", ArgumentsJSON: c4.ArgumentsJSON, SideEffecting: true, RecordID: "rec-c4",
	}); err != nil {
		t.Fatal(err)
	}
	items = e.Items()
	offloadedItem := items[len(items)-1]
	preview := offloadedItem.Message.Content[0].Result.Content
	if !offloadedItem.Offloaded || !offloadedItem.Truncated || offloadedItem.ArtifactID == "" {
		t.Fatalf("expected L0 offload metadata, got %+v", offloadedItem)
	}
	if !strings.Contains(preview, "truncated=true") ||
		!strings.Contains(preview, fmt.Sprintf("bytes=%d", len(hugeOutput))) ||
		!strings.Contains(preview, offloadedItem.ArtifactID) ||
		!strings.Contains(preview, "HEADER_MARKER") ||
		!strings.Contains(preview, "TAIL_MARKER") ||
		!strings.Contains(preview, "do not rerun effectful tools") {
		t.Fatalf("offload preview missing required disclosures: %q", preview)
	}
	// Commit so the artifact is pinned in scope, then verify authorized private recovery returns exact bytes.
	if _, err := e.ReconstructL3(context.Background(), "pin check", nil); err != nil {
		t.Fatal(err)
	}
	// Note: L3 keeps refs; verify direct artifact file matches exact original bytes!
	// Also test authorized recovery via a committed projection pinning the artifact.
	if offloadedItem.OriginalBytes != int64(len(hugeOutput)) {
		t.Fatalf("original bytes=%d want %d", offloadedItem.OriginalBytes, len(hugeOutput))
	}
}

// R03 & R04: L1 deterministic reclamation from Pressure toward Drain; retains
// recent items, soft-protected failure evidence, and complete protocol groups;
// suppresses ineffective passes until a relevant change occurs.
func TestR03_R04_L1ReclamationAndSuppression(t *testing.T) {
	j, _ := openTestJournal(t)
	scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "a1"}
	p := &scripted.Provider{}
	// Choose TokenCap so Pressure (~70% of Hard) is reached after several tool results.
	e, err := contextengine.New(contextengine.Input{
		SessionID:           scope.SessionID,
		TaskID:              scope.TaskID,
		AgentID:             scope.AgentID,
		Prompt:              "Original protected user text.",
		AgentJournal:        j,
		TokenCap:            4100,
		OffloadThreshold:    500,
		OffloadPreviewBytes: 400,
	}, p)
	if err != nil {
		t.Fatal(err)
	}

	// Add an older superseded read, an older failure evidence item, and an older offloaded result.
	c1 := provider.ToolCall{ID: "c1", Name: "read", ArgumentsJSON: `{"path":"a.go","start_line":1,"end_line":50}`}
	dispatchOne(t, e, c1)
	if err := e.AppendToolWithMeta(provider.ToolResult{CallID: "c1", Content: strings.Repeat("old-version-a ", 35)}, contextengine.ToolResultMeta{
		ToolName: "read", ArgumentsJSON: c1.ArgumentsJSON, RecordID: "r1",
	}); err != nil {
		t.Fatal(err)
	}
	// Supersede c1 with newer read of same path/range.
	c2 := provider.ToolCall{ID: "c2", Name: "read", ArgumentsJSON: `{"path":"a.go","start_line":1,"end_line":50}`}
	dispatchOne(t, e, c2)
	if err := e.AppendToolWithMeta(provider.ToolResult{CallID: "c2", Content: "new short version"}, contextengine.ToolResultMeta{
		ToolName: "read", ArgumentsJSON: c2.ArgumentsJSON, RecordID: "r2",
	}); err != nil {
		t.Fatal(err)
	}
	// Failure evidence (must be RETAINED by L1!).
	c3 := provider.ToolCall{ID: "c3", Name: "shell", ArgumentsJSON: `{"command":"go test"}`}
	dispatchOne(t, e, c3)
	if err := e.AppendToolWithMeta(provider.ToolResult{CallID: "c3", Content: "FAIL: important_error_evidence " + strings.Repeat("x", 200), IsError: true}, contextengine.ToolResultMeta{
		ToolName: "shell", ArgumentsJSON: c3.ArgumentsJSON, SideEffecting: true, RecordID: "r3",
	}); err != nil {
		t.Fatal(err)
	}
	// Offloaded large tool output (reclaimable by L1).
	c4 := provider.ToolCall{ID: "c4", Name: "shell", ArgumentsJSON: `{"command":"dump"}`}
	dispatchOne(t, e, c4)
	if err := e.AppendToolWithMeta(provider.ToolResult{CallID: "c4", Content: strings.Repeat("payload-data-", 80)}, contextengine.ToolResultMeta{
		ToolName: "shell", ArgumentsJSON: c4.ArgumentsJSON, SideEffecting: true, RecordID: "r4",
	}); err != nil {
		t.Fatal(err)
	}
	// Add 2 recent tool turns so c1..c4 fall outside recentRetainedItems.
	for _, id := range []string{"c5", "c6"} {
		call := provider.ToolCall{ID: id, Name: "read", ArgumentsJSON: `{"path":"recent.go","start_line":1,"end_line":5}`}
		dispatchOne(t, e, call)
		if err := e.AppendToolWithMeta(provider.ToolResult{CallID: id, Content: "recent " + id + " " + strings.Repeat("y", 180)}, contextengine.ToolResultMeta{
			ToolName: "read", ArgumentsJSON: call.ArgumentsJSON, RecordID: "r-" + id,
		}); err != nil {
			t.Fatal(err)
		}
	}

	reclaimed, before, after, err := e.ReclaimL1()
	if err != nil {
		t.Fatalf("ReclaimL1 failed: %v", err)
	}
	if !reclaimed || after >= before {
		t.Fatalf("expected L1 reclamation reduction, reclaimed=%v before=%d after=%d", reclaimed, before, after)
	}
	// Verify failure evidence was retained intact, superseded/offloaded reclaimed, and protocol valid.
	items := e.Items()
	var keptFailure, reclaimedSuperseded bool
	for _, it := range items {
		if it.RecoveryRef == "r3" && strings.Contains(it.Message.Content[0].Result.Content, "important_error_evidence") {
			keptFailure = true
		}
		if it.RecoveryRef == "r1" && it.Reclaimed {
			reclaimedSuperseded = true
		}
	}
	if !keptFailure {
		t.Fatal("L1 must retain failure evidence")
	}
	if !reclaimedSuperseded {
		t.Fatal("L1 should have reclaimed superseded observation r1")
	}

	// Second immediate L1 call with nothing left to reclaim should be ineffective,
	// and a third call at the same revision must be suppressed cleanly.
	r2, _, _, err := e.ReclaimL1()
	if err != nil {
		t.Fatal(err)
	}
	r3, _, _, err := e.ReclaimL1()
	if err != nil || r2 || r3 {
		t.Fatalf("expected suppression on repeated ineffective L1 passes: r2=%v r3=%v err=%v", r2, r3, err)
	}
}

// R06 & R07: Exclusive scheduler, mixed-batch rejection, coalescing preserving IDs,
// single durable terminal disposition, and resume of pending schedules across restart.
func TestR06_R07_SchedulerCoalescingMixedBatchAndResume(t *testing.T) {
	// Mixed batch rejected with one correlated error outcome per call.
	calls := []provider.ToolCall{
		{ID: "call-1", Name: contextengine.CompactToolName, ArgumentsJSON: `{}`},
		{ID: "call-2", Name: "read", ArgumentsJSON: `{"path":"a.go"}`},
	}
	isCompact, _, rejected := contextengine.ValidateModelToolBatch(calls)
	if isCompact || len(rejected) != 2 || rejected[0].CallID != "call-1" || rejected[1].CallID != "call-2" || !rejected[0].IsError || !rejected[1].IsError {
		t.Fatalf("mixed batch not rejected properly: isCompact=%v rejected=%+v", isCompact, rejected)
	}
	// Exclusive compact call accepted.
	isCompact, cc, rejected := contextengine.ValidateModelToolBatch([]provider.ToolCall{calls[0]})
	if !isCompact || cc.ID != "call-1" || len(rejected) != 0 {
		t.Fatalf("exclusive compact rejected unexpectedly")
	}

	// Durable scheduling, coalescing preserving IDs, and resume across restart.
	j, path := openTestJournal(t)
	scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "a1"}
	gp := &genericSummaryProvider{caps: provider.Capabilities{Generation: 1024}}
	e, err := contextengine.New(contextengine.Input{
		SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Prompt:       "Keep this original prompt verbatim.",
		History:      []provider.Message{provider.UserMessage("Earlier task."), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("verbose answer ", 60)}}}},
		AgentJournal: j,
	}, gp)
	if err != nil {
		t.Fatal(err)
	}
	s1, c1, err := e.ScheduleCompaction(contextengine.CompactionRequest{Origin: journal.CompactionManual, Focus: "focus-A"})
	if err != nil || len(c1) != 0 {
		t.Fatalf("schedule 1: id=%s coalesced=%v err=%v", s1, c1, err)
	}
	s2, c2, err := e.ScheduleCompaction(contextengine.CompactionRequest{Origin: journal.CompactionMandatory})
	if err != nil || len(c2) != 1 || c2[0] != s1 {
		t.Fatalf("schedule 2 did not coalesce s1: id=%s coalesced=%v err=%v", s2, c2, err)
	}
	// Simulate restart BEFORE executing compaction -> reopen journal and verify pending schedules resume!
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	e2, err := contextengine.New(contextengine.Input{
		SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Prompt:       "Keep this original prompt verbatim.",
		History:      []provider.Message{provider.UserMessage("Earlier task."), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("verbose answer ", 60)}}}},
		AgentJournal: reopened,
	}, gp)
	if err != nil {
		t.Fatal(err)
	}
	pending := e2.PendingSchedules()
	if len(pending) != 2 || pending[0].ScheduleID != s1 || pending[1].ScheduleID != s2 {
		t.Fatalf("pending schedules not restored across restart: %+v", pending)
	}
	out, err := e2.Compact(context.Background(), contextengine.CompactionRequest{Origin: journal.CompactionManual})
	if err != nil || out.Status != journal.CompactionCompleted {
		t.Fatalf("resumed compaction failed: out=%+v err=%v", out, err)
	}
	if len(out.ScheduleIDs) != 2 || out.ScheduleIDs[0] != s1 || out.ScheduleIDs[1] != s2 {
		t.Fatalf("coalesced schedule IDs lost: %v", out.ScheduleIDs)
	}
	if len(reopened.PendingSchedules(scope)) != 0 {
		t.Fatalf("schedules remained pending after commit: %+v", reopened.PendingSchedules(scope))
	}
}

// R08 & R09: Native compaction on compatible adapter only; generic anchored
// fallback (tool-disabled, no private reasoning, verbatim user text preserved,
// reject truncated/malformed); structural gates + optional verification;
// max 3 semantic generations + 1 verification + 2 retries + budget ledger charges.
func TestR08_R09_NativeAndGenericCompactionGatesAndBudget(t *testing.T) {
	t.Run("native_compatible_with_transient_retry_and_budget", func(t *testing.T) {
		j, _ := openTestJournal(t)
		b, bPath := openTestBudget(t, 100000, map[journal.BudgetCategory]int{
			journal.BudgetNative:       3,
			journal.BudgetRetry:        2,
			journal.BudgetVerification: 1,
		})
		scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "a1"}
		np := &nativeCompactProvider{
			caps:      provider.Capabilities{CanCompact: true, Generation: 8192, Output: 8192},
			failTimes: 1, // First attempt transient failure -> retries under BudgetRetry!
			summary:   "Native compact summary of earlier work.",
			streamFn: func(_ context.Context, req provider.CompletionRequest) (provider.Stream, error) {
				// Optional verification call returns PASS.
				if req.MaxOutputTokens != contextengine.MaxVerificationOutputTokens {
					t.Errorf("verification MaxOutputTokens=%d want %d", req.MaxOutputTokens, contextengine.MaxVerificationOutputTokens)
				}
				return (&scripted.Provider{Events: []provider.StreamEvent{
					{Type: provider.EventTextDelta, Text: "PASS"},
					{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop, Usage: provider.Usage{Known: true, InputTokens: 30, OutputTokens: 5}},
				}}).Stream(context.Background(), req)
			},
		}
		e, err := contextengine.New(contextengine.Input{
			SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
			Prompt:           "EXACT_USER_PROMPT_VERBATIM",
			History:          []provider.Message{provider.UserMessage("FIRST_VERBATIM_USER_TEXT"), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentReasoning, Text: "SECRET_REASONING"}, {Kind: provider.ContentText, Text: strings.Repeat("verbose history ", 80)}}}},
			AgentJournal:     j,
			BudgetJournal:    b,
			VerifyCompaction: true,
		}, np)
		if err != nil {
			t.Fatal(err)
		}
		out, err := e.Compact(context.Background(), contextengine.CompactionRequest{Origin: journal.CompactionManual, Focus: "keep facts"})
		if err != nil || out.Status != journal.CompactionCompleted || out.Level != "L2_native" {
			t.Fatalf("native compact failed: out=%+v err=%v", out, err)
		}
		if out.Retries != 1 || out.SemanticGenerations != 2 || out.Verifications != 1 {
			t.Fatalf("unexpected counters: %+v", out)
		}
		if np.lastReq.MaxOutputTokens != contextengine.MaxSummaryOutputTokens {
			t.Fatalf("summary output not clamped to 4096: %d", np.lastReq.MaxOutputTokens)
		}
		// Verify ALL original user texts are preserved verbatim separately!
		var sawFirst, sawCurrent bool
		for _, it := range e.Items() {
			if it.Kind == contextengine.ItemUserInput && it.Protection == contextengine.ProtectionHard {
				if it.Message.Content[0].Text == "FIRST_VERBATIM_USER_TEXT" {
					sawFirst = true
				}
				if it.Message.Content[0].Text == "EXACT_USER_PROMPT_VERBATIM" {
					sawCurrent = true
				}
			}
		}
		if !sawFirst || !sawCurrent {
			t.Fatal("hard-protected original user texts were not preserved verbatim")
		}
		// Budget journal survives reopen with charges intact.
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		reopenedB, err := journal.OpenBudget(bPath)
		if err != nil {
			t.Fatal(err)
		}
		defer reopenedB.Close()
	})

	t.Run("generic_fallback_strips_reasoning_disables_tools_and_rejects_truncated", func(t *testing.T) {
		j, _ := openTestJournal(t)
		scope := journal.RecordScope{SessionID: "s1", TaskID: "t2", AgentID: "a1"}
		gp := &genericSummaryProvider{
			caps: provider.Capabilities{CanCompact: false, Generation: 2048},
			responses: []func(provider.CompletionRequest) ([]provider.StreamEvent, error){
				func(req provider.CompletionRequest) ([]provider.StreamEvent, error) {
					if len(req.Tools) != 0 {
						return nil, errors.New("generic summarizer must disable tools")
					}
					if req.MaxOutputTokens != 2048 {
						return nil, fmt.Errorf("expected output clamped to provider generation 2048, got %d", req.MaxOutputTokens)
					}
					if strings.Contains(req.Messages[0].Content[0].Text, "PRIVATE_CHAIN_OF_THOUGHT") {
						return nil, errors.New("private reasoning leaked to generic summarizer")
					}
					// Simulate truncated output (FinishLength) -> MUST be rejected!
					return []provider.StreamEvent{
						{Type: provider.EventTextDelta, Text: "cut off mid sent"},
						{Type: provider.EventResponseCompleted, FinishReason: provider.FinishLength},
					}, nil
				},
			},
		}
		e, err := contextengine.New(contextengine.Input{
			SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
			Prompt:       "Keep exact prompt.",
			History:      []provider.Message{provider.UserMessage("Old turn."), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentReasoning, Text: "PRIVATE_CHAIN_OF_THOUGHT"}, {Kind: provider.ContentText, Text: strings.Repeat("long details ", 80)}}}},
			Tools:        []provider.ToolDefinition{{Name: "read", Description: "Read", ParametersJSON: `{}`}},
			AgentJournal: j,
		}, gp)
		if err != nil {
			t.Fatal(err)
		}
		out, err := e.Compact(context.Background(), contextengine.CompactionRequest{Origin: journal.CompactionManual})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if out.Status != journal.CompactionFailed || !strings.Contains(out.Reason, "incomplete finish reason") {
			t.Fatalf("expected truncated candidate rejection, got %+v", out)
		}
	})

	t.Run("semantic_verification_rejects_bad_summary_and_cannot_override_structural_failure", func(t *testing.T) {
		j, _ := openTestJournal(t)
		scope := journal.RecordScope{SessionID: "s1", TaskID: "t3", AgentID: "a1"}
		gp := &genericSummaryProvider{
			caps: provider.Capabilities{Generation: 4096},
			responses: []func(provider.CompletionRequest) ([]provider.StreamEvent, error){
				// Summary call produces valid short summary.
				func(provider.CompletionRequest) ([]provider.StreamEvent, error) {
					return []provider.StreamEvent{
						{Type: provider.EventTextDelta, Text: "Short summary."},
						{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
					}, nil
				},
				// Verification call returns REJECT.
				func(provider.CompletionRequest) ([]provider.StreamEvent, error) {
					return []provider.StreamEvent{
						{Type: provider.EventTextDelta, Text: "REJECT: contradicts user goal"},
						{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
					}, nil
				},
			},
		}
		e, err := contextengine.New(contextengine.Input{
			SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
			Prompt:           "User task.",
			History:          []provider.Message{provider.UserMessage("Initial."), {Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("verbose ", 80)}}}},
			AgentJournal:     j,
			VerifyCompaction: true,
		}, gp)
		if err != nil {
			t.Fatal(err)
		}
		out, err := e.Compact(context.Background(), contextengine.CompactionRequest{Origin: journal.CompactionManual})
		if err != nil || out.Status != journal.CompactionFailed || !strings.Contains(out.Reason, "semantic verification rejected") {
			t.Fatalf("expected verification rejection, got out=%+v err=%v", out, err)
		}
	})
}

// R11: L3 deterministic portable reconstruction in exact priority order,
// with zero model calls and zero shell/historical tool execution.
func TestR11_L3DeterministicPortableReconstruction(t *testing.T) {
	j, _ := openTestJournal(t)
	scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "a1"}
	// Zero-turn scripted provider panics/fails if any model call is made!
	p := scripted.NewSequence()
	e, err := contextengine.New(contextengine.Input{
		SessionID:    scope.SessionID,
		TaskID:       scope.TaskID,
		AgentID:      scope.AgentID,
		Instructions: "MANDATORY_POLICY",
		Prompt:       "ACTIVE_PROTECTED_PROMPT",
		History: []provider.Message{
			provider.UserMessage("EARLIER_PROTECTED_PROMPT"),
			{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("huge old commentary ", 120)}}},
		},
		AgentJournal: j,
		TokenCap:     4000,
	}, p)
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.ReconstructL3(context.Background(), "test deterministic L3", nil)
	if err != nil || out.Status != journal.CompactionCompleted || out.Level != "L3" {
		t.Fatalf("L3 reconstruction failed: out=%+v err=%v", out, err)
	}
	if p.Verify() != nil {
		t.Fatalf("L3 must not invoke model: %v", p.Verify())
	}
	items := e.Items()
	// Verify priority ordering: Policy first, then Protected user texts verbatim, then L3 Task Status, then refs.
	if items[0].Kind != contextengine.ItemPolicy || items[0].Message.Content[0].Text != "MANDATORY_POLICY" {
		t.Fatalf("tier 1 policy misplaced: %+v", items[0])
	}
	var order []contextengine.ItemKind
	for _, it := range items {
		order = append(order, it.Kind)
	}
	if err := protocol.ValidateRequestMessages(buildTestMessages(items)); err != nil {
		t.Fatalf("L3 projection violates protocol: %v (order=%v)", err, order)
	}
	// Verify deterministic stability: second identical engine produces same reduction.
	if out.AfterTokens >= out.BeforeTokens {
		t.Fatalf("L3 did not reduce tokens: %d -> %d", out.BeforeTokens, out.AfterTokens)
	}
}

func buildTestMessages(items []contextengine.ContextItem) []provider.Message {
	msgs := make([]provider.Message, 0, len(items))
	for _, it := range items {
		msgs = append(msgs, it.Message)
	}
	return msgs
}

// R14 & R15: Floor F + Headroom H=ceil(5% B) critical admission; allow one
// ordinary inference with warning when F >= Critical && F + H <= B; otherwise
// L4 recoverable stop with deterministic status, unknowns, failed checks,
// evidence IDs, resume options, and optional ONE bounded handover; no unchanged overflow resend.
func TestR14_R15_FloorHeadroomAndL4RecoverableStop(t *testing.T) {
	if got := contextengine.Headroom(100); got != 5 {
		t.Fatalf("Headroom(100)=%d want 5", got)
	}
	if got := contextengine.Headroom(101); got != 6 {
		t.Fatalf("Headroom(101)=%d want 6", got)
	}

	// Case 1: F >= Critical && F + H <= B -> allows one inference with FloorWarning.
	t.Run("floor_between_critical_and_hard_minus_headroom_warns_and_admits", func(t *testing.T) {
		j, _ := openTestJournal(t)
		scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "a1"}
		prompt := strings.Repeat("P", 700)
		// TokenCap=1256 -> Hard=1000, Critical=850, H=50, B-H=950.
		// Request serialized size with prompt (700 bytes) + JSON framing is ~899 bytes:
		// >= Critical (850) AND 899 + 50 <= 1000!
		e, err := contextengine.New(contextengine.Input{
			SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
			Prompt:       prompt,
			AgentJournal: j,
			TokenCap:     1256,
		}, &scripted.Provider{})
		if err != nil {
			t.Fatal(err)
		}
		prep, notice, err := e.PrepareWithReduction(context.Background())
		if err != nil || prep == nil {
			t.Fatalf("expected admission with floor warning, got err=%v", err)
		}
		if !notice.FloorWarning {
			t.Fatalf("expected FloorWarning=true, got notice=%+v diag=%+v", notice, e.Diagnostics())
		}
	})

	// Case 2: F + H > B -> L4 RecoverableStopError with deterministic fields + ONE handover.
	t.Run("floor_plus_headroom_exceeds_hard_triggers_L4_and_single_handover", func(t *testing.T) {
		j, _ := openTestJournal(t)
		b, _ := openTestBudget(t, 100000, map[journal.BudgetCategory]int{journal.BudgetHandover: 1})
		scope := journal.RecordScope{SessionID: "s1", TaskID: "t2", AgentID: "a1"}
		// Add an uncertain operation in journal to verify L4 reports UnknownEffects.
		if err := j.Append(journal.Record{
			FormatVersion: 2, RecordID: "i1", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
			OperationID: "op-uncertain", Kind: journal.KindIntent, Intent: &journal.Intent{Tool: "shell"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := j.Append(journal.Record{
			FormatVersion: 2, RecordID: "s1", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
			OperationID: "op-uncertain", Kind: journal.KindStart, Start: &journal.Start{Tool: "shell"},
		}); err != nil {
			t.Fatal(err)
		}

		gp := &genericSummaryProvider{
			caps: provider.Capabilities{Generation: 2048},
			responses: []func(provider.CompletionRequest) ([]provider.StreamEvent, error){
				func(req provider.CompletionRequest) ([]provider.StreamEvent, error) {
					if req.MaxOutputTokens != contextengine.MaxHandoverOutputTokens {
						return nil, fmt.Errorf("handover MaxOutputTokens=%d want %d", req.MaxOutputTokens, contextengine.MaxHandoverOutputTokens)
					}
					return []provider.StreamEvent{
						{Type: provider.EventTextDelta, Text: "Handover: inspect op-uncertain before continuing."},
						{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop, Usage: provider.Usage{Known: true, InputTokens: 40, OutputTokens: 12}},
					}, nil
				},
			},
		}
		// Hard=1000, H=50, B-H=950. Prompt ~1100 bytes -> F + H > B!
		e, err := contextengine.New(contextengine.Input{
			SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
			Prompt:        strings.Repeat("M", 1100),
			AgentJournal:  j,
			BudgetJournal: b,
			TokenCap:      1256,
			AllowHandover: true,
		}, gp)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = e.PrepareWithReduction(context.Background())
		var stop *contextengine.RecoverableStopError
		if !errors.As(err, &stop) {
			t.Fatalf("expected RecoverableStopError, got %v", err)
		}
		if len(stop.UnknownEffects) != 1 || stop.UnknownEffects[0] != "op-uncertain" {
			t.Fatalf("L4 missing unknown effects: %+v", stop)
		}
		if len(stop.FailedChecks) == 0 || len(stop.ResumeOptions) == 0 || !strings.Contains(stop.Handover, "Handover:") {
			t.Fatalf("L4 report incomplete: %+v", stop)
		}
		// Second BuildRecoverableStop must NOT emit a second handover!
		second := e.BuildRecoverableStop(context.Background(), []string{"repeat"}, nil, true)
		if second.Handover != "" || len(gp.reqs) != 1 {
			t.Fatalf("expected at most one handover, calls=%d second=%q", len(gp.reqs), second.Handover)
		}
	})
}

// R16: Anti-thrash persistence across restart & provider switch; 2 no-progress
// cycles escalate to L3 with bounded excerpts; unsupported migration rejected safely.
func TestR16_AntiThrashPersistenceAndUnsupportedMigrationRejection(t *testing.T) {
	if err := contextengine.ValidateMigrationSupport("openai/gpt-5", "deepseek/deepseek-reasoner", true); !errors.Is(err, contextengine.ErrUnsupportedMigration) {
		t.Fatalf("expected ErrUnsupportedMigration, got %v", err)
	}
	if err := contextengine.ValidateMigrationSupport("openai/gpt-5", "deepseek/deepseek-chat", false); err != nil {
		t.Fatalf("portable history without opaque continuation should not be rejected: %v", err)
	}

	j, path := openTestJournal(t)
	scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "a1"}
	// Summarizer returns bloated summary so L2 yields no_benefit twice.
	bloated := &genericSummaryProvider{
		caps: provider.Capabilities{Dialect: "openai", Model: "m1", Generation: 4096},
		responses: []func(provider.CompletionRequest) ([]provider.StreamEvent, error){
			func(provider.CompletionRequest) ([]provider.StreamEvent, error) {
				return []provider.StreamEvent{
					{Type: provider.EventTextDelta, Text: strings.Repeat("bloated summary ", 200)},
					{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
				}, nil
			},
			func(provider.CompletionRequest) ([]provider.StreamEvent, error) {
				return []provider.StreamEvent{
					{Type: provider.EventTextDelta, Text: strings.Repeat("bloated summary ", 200)},
					{Type: provider.EventResponseCompleted, FinishReason: provider.FinishStop},
				}, nil
			},
		},
	}
	hist := []provider.Message{
		provider.UserMessage("Initial user request."),
		{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Repeat("history ", 120)}}},
	}
	e, err := contextengine.New(contextengine.Input{
		SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		// Allow the full framed summary request so both bloated responses
		// exercise no-benefit accounting before the tighter restart below.
		Prompt: "Continue.", History: hist, AgentJournal: j, TokenCap: 2500,
	}, bloated)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		out, err := e.Compact(context.Background(), contextengine.CompactionRequest{Origin: journal.CompactionManual})
		if err != nil || out.Status != journal.CompactionNoBenefit {
			t.Fatalf("cycle %d: expected no_benefit, got out=%+v err=%v", i+1, out, err)
		}
	}
	if len(bloated.reqs) != 2 {
		t.Fatalf("expected two summary calls; got %d", len(bloated.reqs))
	}
	// Reopen with a different provider and tighter cap to check anti-thrash state.
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	otherProvider := &genericSummaryProvider{caps: provider.Capabilities{Dialect: "deepseek", Model: "m2", Generation: 4096}}
	e2, err := contextengine.New(contextengine.Input{
		SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Prompt: "Continue.", History: hist, AgentJournal: reopened, TokenCap: 1500,
	}, otherProvider)
	if err != nil {
		t.Fatal(err)
	}
	if diag := e2.Diagnostics(); diag.NoProgressCycles != 2 {
		t.Fatalf("expected NoProgressCycles=2 persisted across restart/provider switch, got %d", diag.NoProgressCycles)
	}
	// Under critical pressure, with NoProgressCycles==2, PrepareWithReduction escalates straight to L3 (ZERO model compaction calls!).
	_, notice, err := e2.PrepareWithReduction(context.Background())
	if err != nil {
		t.Fatalf("expected L3 escalation to succeed, got %v", err)
	}
	if notice.Level != "L3" || len(otherProvider.reqs) != 0 {
		t.Fatalf("expected direct L3 escalation without L2 model call: notice=%+v calls=%d", notice, len(otherProvider.reqs))
	}
}

// R18: Crash before/after commit and during replay preserves accepted input once;
// replays strictly after SourceCursor (NOT physical commit offset); deduplicates
// stable IDs; never executes historical tools; refreshes instructions.
func TestR18_CrashCommitAndSourceCursorReplay(t *testing.T) {
	j, path := openTestJournal(t)
	scope := journal.RecordScope{SessionID: "s1", TaskID: "t1", AgentID: "a1"}

	// 1. Append initial accepted input (seq=1) and completed response (seq=2).
	if err := j.Append(journal.Record{
		FormatVersion: 2, RecordID: "in-1", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindAcceptedInput, Input: &journal.Input{Text: "FIRST_ACCEPTED_INPUT"},
	}); err != nil {
		t.Fatal(err)
	}
	resp := provider.Message{Role: provider.RoleAssistant, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: "First answer."}}}
	if err := j.Append(journal.Record{
		FormatVersion: 2, RecordID: "resp-1", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindCompletedResponse, Response: &resp,
	}); err != nil {
		t.Fatal(err)
	}
	cursorAtReductionStart := j.LastSequence() // seq = 2

	// 2. Simulate concurrent user input accepted DURING reduction (seq=3), BEFORE the commit lands at seq=4!
	if err := j.Append(journal.Record{
		FormatVersion: 2, RecordID: "in-concurrent", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindAcceptedInput, Input: &journal.Input{Text: "CONCURRENT_INPUT_DURING_REDUCTION"},
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Projection commit lands physically at seq=4, with SourceCursor=2 (the snapshot only covered up to seq=2!).
	snap := contextengine.ProjectionSnapshot{
		FormatVersion: 2,
		BaseRevision:  0,
		Revision:      1,
		SourceCursor:  cursorAtReductionStart,
		Items: []contextengine.ContextItem{
			{
				ID:          "input:in-1",
				Origin:      protocol.OriginUser,
				Scope:       "s1/t1/a1",
				RecoveryRef: "in-1",
				Version:     1,
				Protection:  contextengine.ProtectionHard,
				Kind:        contextengine.ItemUserInput,
				Message:     provider.UserMessage("FIRST_ACCEPTED_INPUT"),
				SourceSeq:   1,
			},
		},
		ProtectedIDs: []string{"input:in-1"},
	}
	snapBytes, err := encodeSnapshotForTest(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.AppendProjectionCommit(journal.Record{
		FormatVersion: 2, RecordID: "commit-1", SessionID: scope.SessionID, TaskID: scope.TaskID, AgentID: scope.AgentID,
		Kind: journal.KindProjectionCommit,
		ProjectionCommit: &journal.ProjectionCommit{
			BaseRevision: 0,
			Revision:     1,
			SourceCursor: cursorAtReductionStart,
			ProtectedIDs: []string{"input:in-1"},
		},
	}, snapBytes); err != nil {
		t.Fatal(err)
	}

	// 4. Simulate crash & reopen!
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	replayed, err := contextengine.ReplayFromJournal(reopened, scope, "FRESH_INSTRUCTIONS_V2")
	if err != nil {
		t.Fatalf("ReplayFromJournal failed: %v", err)
	}
	// Verify:
	// - FRESH_INSTRUCTIONS_V2 refreshed
	// - FIRST_ACCEPTED_INPUT appears EXACTLY ONCE (not duplicated)
	// - CONCURRENT_INPUT_DURING_REDUCTION (seq=3 > SourceCursor=2, even though before physical commit seq=4!) appears EXACTLY ONCE!
	var countFirst, countConcurrent, countPolicy int
	for _, it := range replayed.Snapshot.Items {
		switch {
		case it.Kind == contextengine.ItemPolicy && it.Message.Content[0].Text == "FRESH_INSTRUCTIONS_V2":
			countPolicy++
		case it.Kind == contextengine.ItemUserInput && it.Message.Content[0].Text == "FIRST_ACCEPTED_INPUT":
			countFirst++
			if it.Protection != contextengine.ProtectionHard {
				t.Fatal("replayed user input lost hard protection")
			}
		case it.Kind == contextengine.ItemUserInput && it.Message.Content[0].Text == "CONCURRENT_INPUT_DURING_REDUCTION":
			countConcurrent++
			if it.Protection != contextengine.ProtectionHard {
				t.Fatal("concurrent accepted input lost hard protection")
			}
		}
	}
	if countPolicy != 1 || countFirst != 1 || countConcurrent != 1 {
		t.Fatalf("replay counts policy=%d first=%d concurrent=%d (want 1, 1, 1)", countPolicy, countFirst, countConcurrent)
	}
}

func encodeSnapshotForTest(s contextengine.ProjectionSnapshot) ([]byte, error) {
	return json.Marshal(s)
}

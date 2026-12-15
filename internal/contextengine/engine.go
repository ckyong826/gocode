// Package contextengine owns the run-local normalized projection and admission.
package contextengine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"reflect"
	"slices"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
)

const DefaultBytes = 2 << 20
const DefaultInputTokens = 128 << 10
const UnknownModelInputTokens = 32 << 10
const MaxWireBytes = 8 << 20

type Budget struct {
	Drain, Pressure, Critical, Hard int
}

// NewBudget computes min(I, W-G, C)-M, with integer floor thresholds.
func NewBudget(c provider.Capabilities, cap, margin int) (Budget, error) {
	if cap <= 0 || margin < 0 || c.Window < 0 || c.Input < 0 || c.Output < 0 ||
		c.Generation < 0 || (c.Output > 0 && c.Generation > c.Output) {
		return Budget{}, errors.New("invalid model budget")
	}
	hard := cap
	if c.Input > 0 {
		hard = min(hard, c.Input)
	}
	if c.Window > 0 {
		if c.Generation >= c.Window {
			return Budget{}, errors.New("generation exhausts context window")
		}
		hard = min(hard, c.Window-c.Generation)
	}
	hard -= margin
	if hard < 10 {
		return Budget{}, errors.New("insufficient input budget")
	}
	// Avoid multiplication overflow for externally supplied integer limits.
	pct := func(n int) int { return hard/100*n + hard%100*n/100 }
	b := Budget{Drain: pct(50), Pressure: pct(70), Critical: pct(85), Hard: hard}
	if !(0 < b.Drain && b.Drain < b.Pressure && b.Pressure < b.Critical && b.Critical < b.Hard) {
		return Budget{}, errors.New("invalid context thresholds")
	}
	return b, nil
}

type Limit struct {
	Kind        string
	Used, Bound int
}

func (e *Limit) Error() string { return "context admission limit: " + e.Kind }

type Input struct {
	History          []provider.Message
	SessionID        string
	Instructions     string
	Prompt           string
	Tools            []provider.ToolDefinition
	MaxBytes         int
	TokenCap         int
	AllowRemoteCount bool
}

type Snapshot struct {
	LogicalTurn uint64
	Revision    uint64
	Messages    int
	Bytes       int
	Tokens      int
	Budget      Budget
	Usage       UsageTotals
}

type UsageTotals struct {
	Input, Output  int64
	Known, Missing int
}

// Engine is a single-owner run-local projection. Legacy session persistence
// remains authoritative for completed history; no in-turn replay is enabled.
type Engine struct {
	request                      provider.CompletionRequest
	prefix, turnStart, byteLimit int
	turn, revision               uint64
	pending                      []string
	closed                       bool
	sizer                        Sizer
	budget                       Budget
	caps                         provider.Capabilities
	backend                      provider.Provider
	snapshot                     Snapshot
	calibrated                   int64
	calibrationBase              provider.Prepared
	lastDispatched               provider.Prepared
	usageObserved                bool
	dispatchedRevision           uint64
	allowRemoteCount             bool
	countCalls                   int
	runID                        string
	events                       []protocol.EventIdentity
	seenCalls                    map[string]bool
	responsePending              bool
}

// New validates completed history before opening a real user turn. Internal
// notices cannot enter via a synthetic RoleUser: only New creates a user turn.
func New(input Input, p provider.Provider) (*Engine, error) {
	if err := protocol.ValidateHistory(input.History); err != nil {
		return nil, err
	}
	if input.MaxBytes < 0 || input.MaxBytes > DefaultBytes || input.TokenCap < 0 || input.TokenCap > DefaultBytes {
		return nil, errors.New("invalid context limits")
	}
	maxBytes := input.MaxBytes
	if maxBytes == 0 {
		maxBytes = DefaultBytes
	}
	c := provider.Capabilities{}
	cap := DefaultInputTokens
	if pp, ok := p.(provider.CapabilityProvider); ok {
		c = pp.Capabilities()
	}
	if c.Window == 0 && c.Input == 0 {
		cap = UnknownModelInputTokens
	}
	if input.TokenCap > 0 {
		cap = input.TokenCap
	}
	b, err := NewBudget(c, cap, 256)
	if err != nil {
		return nil, err
	}
	e := &Engine{request: Build(input, true), byteLimit: maxBytes, budget: b, caps: c, backend: p, turn: 1, revision: 1, allowRemoteCount: input.AllowRemoteCount, runID: rand.Text(), seenCalls: make(map[string]bool)}
	if input.Instructions != "" {
		e.prefix = 1
	}
	historyStream := input.SessionID
	if historyStream == "" {
		historyStream = e.runID + ":history"
	}
	for i, m := range input.History {
		for _, b := range m.Content {
			if b.Kind == provider.ContentToolCall {
				e.seenCalls[b.Call.ID] = true
			}
		}
		origin := protocol.OriginModel
		switch m.Role {
		case provider.RoleUser:
			if i > 0 {
				e.turn++
			}
			origin = protocol.OriginUser
		case provider.RoleTool:
			origin = protocol.OriginTool
		}
		e.events = append(e.events, protocol.EventIdentity{ID: protocol.EventID{Stream: historyStream, Sequence: uint64(i + 1)}, LogicalTurn: e.turn, Origin: origin, Committed: input.SessionID != ""})
	}
	if len(input.History) > 0 {
		e.turn++
	}
	e.record(protocol.OriginUser)
	e.turnStart = len(e.request.Messages) - 1
	return e, nil
}

// Build is the shared normalized construction, also used by diagnostic previews.
func Build(input Input, includePrompt bool) provider.CompletionRequest {
	req := provider.CompletionRequest{Tools: slices.Clone(input.Tools)}
	if input.Instructions != "" {
		req.Messages = append(req.Messages, provider.Message{Role: provider.RoleSystem, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: input.Instructions}}})
	}
	req.Messages = append(req.Messages, CloneMessages(input.History)...)
	if includePrompt {
		req.Messages = append(req.Messages, provider.UserMessage(input.Prompt))
	}
	return req
}

func CloneMessages(messages []provider.Message) []provider.Message {
	result := slices.Clone(messages)
	for i := range result {
		result[i].Content = slices.Clone(result[i].Content)
	}
	return result
}

func (e *Engine) AppendAssistant(m provider.Message, finish provider.FinishReason) error {
	if e.closed || len(e.pending) != 0 || !e.responsePending {
		return errors.New("invalid logical turn response")
	}
	if err := protocol.ValidateAssistant(m, e.seenCalls); err != nil {
		return err
	}
	var pending []string
	reason := false
	for _, b := range m.Content {
		switch b.Kind {
		case provider.ContentReasoning:
			reason = reason || b.Text != ""
		case provider.ContentToolCall:
			pending = append(pending, b.Call.ID)
		case provider.ContentText:
		default:
			return errors.New("invalid assistant content")
		}
	}
	if (finish == provider.FinishToolCalls && len(pending) == 0) ||
		(finish == provider.FinishStop && len(pending) != 0) ||
		(finish != provider.FinishToolCalls && finish != provider.FinishStop) {
		return errors.New("invalid logical turn finish")
	}
	if e.caps.RequiresToolReasoning && len(pending) > 0 && !reason {
		return &provider.Failure{Kind: provider.FailureInvalid, Message: "thinking tool-call history lacks provider reasoning"}
	}
	e.request.Messages = append(e.request.Messages, CloneMessages([]provider.Message{m})...)
	e.record(protocol.OriginModel)
	for _, id := range pending {
		e.seenCalls[id] = true
	}
	e.responsePending = false
	e.pending = pending
	e.closed = finish == provider.FinishStop
	e.revision++
	return nil
}

func (e *Engine) AppendTool(r provider.ToolResult) error {
	if e.closed || len(e.pending) == 0 || e.pending[0] != r.CallID {
		return errors.New("unmatched logical turn tool result")
	}
	e.request.Messages = append(e.request.Messages, provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: r}}})
	e.record(protocol.OriginTool)
	e.pending = e.pending[1:]
	e.revision++
	return nil
}

// EventIdentities returns detached metadata, never private provider state.
func (e *Engine) EventIdentities() []protocol.EventIdentity {
	return slices.Clone(e.events)
}

func (e *Engine) record(origin protocol.Origin) {
	e.events = append(e.events, protocol.EventIdentity{ID: protocol.EventID{Stream: e.runID, Sequence: uint64(len(e.events) + 1)}, LogicalTurn: e.turn, Origin: origin})
}

// Completed returns the v1-compatible transcript only after a complete turn.
func (e *Engine) Completed() ([]provider.Message, error) {
	if !e.closed || len(e.pending) != 0 {
		return nil, errors.New("incomplete logical turn")
	}
	return CloneMessages(e.request.Messages[e.prefix:]), nil
}

func (e *Engine) Bytes() (int, error) { return e.sizer.Size(e.request) }
func (e *Engine) Snapshot() Snapshot  { return e.snapshot }

// Prepare is the only runtime admission path. Providers with a preparer
// return an exact frozen wire candidate. Legacy scripted/custom adapters get
// a detached normalized candidate and a conservative normalized-byte charge.
func (e *Engine) Prepare(ctx context.Context) (provider.Prepared, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e.closed || len(e.pending) != 0 || e.turnStart >= len(e.request.Messages) || e.dispatchedRevision == e.revision {
		return nil, errors.New("unsafe logical turn boundary")
	}
	n, err := e.Bytes()
	if err != nil {
		return nil, err
	}
	e.snapshot.LogicalTurn, e.snapshot.Revision = e.turn, e.revision
	e.snapshot.Tokens = 0
	e.snapshot.Messages, e.snapshot.Bytes, e.snapshot.Budget = len(e.request.Messages), n, e.budget
	if n > e.byteLimit {
		return nil, &Limit{Kind: "bytes", Used: n, Bound: e.byteLimit}
	}
	if e.backend == nil {
		return nil, errors.New("agent has no provider")
	}
	req := provider.CompletionRequest{Messages: CloneMessages(e.request.Messages), Tools: slices.Clone(e.request.Tools)}
	var prepared provider.Prepared
	if pp, ok := e.backend.(provider.PreparingProvider); ok {
		prepared, err = pp.Prepare(req)
		if err != nil {
			return nil, err
		}
	} else {
		prepared = &legacyPrepared{backend: e.backend, request: req, bytes: n}
	}
	if prepared == nil || prepared.WireBytes() <= 0 {
		return nil, errors.New("invalid prepared request")
	}
	wire := prepared.WireBytes()
	if wire > MaxWireBytes {
		return nil, &Limit{Kind: "wire", Used: wire, Bound: MaxWireBytes}
	}
	// Conservative byte-based fallback. It deliberately overestimates typical
	// BPE text, and is not an exact provider token count. The 256-token margin
	// reserves framing not represented by the serialized request.
	estimate := wire
	if e.calibrated > 0 && e.calibrationBase != nil {
		if candidate, ok := prepared.(provider.AppendOnlyPrepared); ok {
			if added, proven := candidate.AddedInputBytes(e.calibrationBase); proven && added >= 0 {
				delta := int64(added)
				if e.calibrated > int64(e.budget.Hard) || delta > int64(e.budget.Hard)-e.calibrated {
					estimate = max(estimate, e.budget.Hard+1)
				} else {
					estimate = int(e.calibrated + delta)
				}
			}
		}
	}
	// An exact count can refine a near-limit estimate. Failure retains the
	// conservative local estimate, never an optimistic default.
	if e.allowRemoteCount && e.caps.CanCount && estimate >= e.budget.Pressure && e.countCalls < 32 {
		if counter, ok := prepared.(provider.CountingPrepared); ok {
			e.countCalls++
			if count, err := counter.Count(ctx); err == nil && count > 0 {
				estimate = count
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}
	e.snapshot.Tokens = estimate
	if estimate > e.budget.Hard {
		return nil, &Limit{Kind: "tokens", Used: estimate, Bound: e.budget.Hard}
	}
	return &revisionPrepared{owner: e, revision: e.revision, inner: prepared}, nil
}

type revisionPrepared struct {
	owner    *Engine
	revision uint64
	inner    provider.Prepared
	sent     bool
}

func (p *revisionPrepared) WireBytes() int { return p.inner.WireBytes() }
func (p *revisionPrepared) Send(ctx context.Context) (provider.Stream, error) {
	if p.sent || p.owner.revision != p.revision || p.owner.dispatchedRevision == p.revision {
		return nil, errors.New("stale or already dispatched request")
	}
	p.sent = true
	p.owner.dispatchedRevision = p.revision
	stream, err := p.inner.Send(ctx)
	if err == nil && stream != nil {
		p.owner.responsePending = true
		p.owner.lastDispatched = p.inner
		p.owner.usageObserved = false
		p.owner.calibrationBase = nil
		p.owner.calibrated = 0
	}
	return stream, err
}

type legacyPrepared struct {
	backend provider.Provider
	request provider.CompletionRequest
	bytes   int
}

func (p *legacyPrepared) WireBytes() int { return p.bytes }
func (p *legacyPrepared) Send(ctx context.Context) (provider.Stream, error) {
	return p.backend.Stream(ctx, p.request)
}

func (e *Engine) Observe(u provider.Usage) {
	// Only usage from a successfully dispatched current response may seed
	// calibration. Preflight and duplicate observations cannot change it.
	if !e.responsePending || e.usageObserved || e.lastDispatched == nil {
		return
	}
	e.usageObserved = true
	e.calibrationBase = nil
	if !u.Known || !u.Valid() {
		e.snapshot.Usage.Missing++
		e.calibrated = 0
		return
	}
	e.snapshot.Usage.Known++
	// Saturate cumulative counters instead of allowing malformed large usage
	// to wrap accounting.
	add := func(a, b int64) int64 {
		const maxInt64 = int64(1<<63 - 1)
		if b > maxInt64-a {
			return maxInt64
		}
		return a + b
	}
	e.snapshot.Usage.Input = add(e.snapshot.Usage.Input, u.InputTokens)
	e.snapshot.Usage.Output = add(e.snapshot.Usage.Output, u.OutputTokens)
	e.calibrated = u.InputTokens
	if u.InputTokens > 0 {
		e.calibrationBase = e.lastDispatched
	}
}

func Measure(req provider.CompletionRequest) (int, error) {
	data, err := json.Marshal(req)
	return len(data), err
}

// Sizer reuses exact JSON sizes only for a verified unchanged prefix.
// Keep an independent snapshot of the counted messages and tool definitions:
// comparing slice identity or message count alone cannot detect replacement.
type Sizer struct {
	total    int
	messages []provider.Message
	tools    []provider.ToolDefinition
}

func (s *Sizer) Size(req provider.CompletionRequest) (int, error) {
	n := len(req.Messages)
	count := len(s.messages)
	// A nonempty prefix has JSON array framing already. Empty and nil slices
	// serialize differently, so use a full measurement in either empty case.
	if count == 0 || n < count ||
		!reflect.DeepEqual(s.messages, req.Messages[:count]) ||
		!reflect.DeepEqual(s.tools, req.Tools) {
		size, err := Measure(req)
		if err != nil {
			return 0, err
		}
		s.total = size
		s.messages = CloneMessages(req.Messages)
		s.tools = slices.Clone(req.Tools)
		return size, nil
	}

	// Compute the increment before updating the snapshot. If measurement fails,
	// the previously counted prefix remains authoritative.
	total := s.total
	for _, msg := range req.Messages[count:] {
		msgBytes, err := json.Marshal(msg)
		if err != nil {
			return 0, err
		}
		total += 1 + len(msgBytes)
	}
	s.messages = append(s.messages, CloneMessages(req.Messages[count:])...)
	s.total = total
	return total, nil
}

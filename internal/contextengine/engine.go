// Package contextengine owns the normalized active projection, durable reduction,
// and model admission.
package contextengine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

const DefaultBytes = 2 << 20

// MaxExplicitInputTokens bounds operator-supplied local token caps independently of byte limits.
const MaxExplicitInputTokens = 2 << 20
const UnknownModelInputTokens = 32 << 10
const MaxWireBytes = 8 << 20
const InputTokenMargin = 256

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
	History   []provider.Message
	SessionID string
	// SummaryTaskID authorizes reuse of the client's manual summary
	// for a matching completed transcript in this session and agent.
	SummaryTaskID       string
	HistoryOnly         bool // /context and /compact have no new user turn.
	TaskID              string
	AgentID             string
	Instructions        string
	Prompt              string
	Tools               []provider.ToolDefinition
	MaxBytes            int
	TokenCap            int
	AllowRemoteCount    bool
	AgentJournal        *journal.Journal
	BudgetJournal       *journal.Journal
	MemoryPool          *journal.MemoryPool
	OffloadThreshold    int
	OffloadPreviewBytes int
	AllowHandover       bool
	VerifyCompaction    bool
}

type Snapshot struct {
	LogicalTurn uint64
	Revision    uint64
	Messages    int
	Bytes       int
	Tokens      int
	Floor       int
	Headroom    int
	Budget      Budget
	Usage       UsageTotals
}

type UsageTotals struct {
	Input, Output  int64
	Known, Missing int
}

// PrepareNotice reports reduction actions or admission warnings triggered while preparing a request.
type PrepareNotice struct {
	Reduced      bool
	Level        string
	Reason       string
	BeforeTokens int
	AfterTokens  int
	FloorWarning bool
	Warning      string
}

// Engine is a single-owner projection and admission engine. When backed by a
// durable v2 AgentJournal, it enables L0-L4 context reduction with atomic
// projection commits and protected original user text.
type Engine struct {
	request                          provider.CompletionRequest
	v1Messages                       []provider.Message
	prefix, turnStart, byteLimit     int
	turn, revision                   uint64
	pending                          []string
	closed                           bool
	normalizedBytes, countedMessages int
	budget                           Budget
	caps                             provider.Capabilities
	backend                          provider.Provider
	snapshot                         Snapshot
	calibrated                       int64
	calibrationBase                  provider.Prepared
	lastDispatched                   provider.Prepared
	usageObserved                    bool
	dispatchedRevision               uint64
	allowRemoteCount                 bool
	countCalls                       int
	runID                            string
	events                           []protocol.EventIdentity
	seenCalls                        map[string]bool
	responsePending                  bool

	// M3 durable projection & reduction state.
	scope               journal.RecordScope
	agentJournal        *journal.Journal
	budgetJournal       *journal.Journal
	memoryPool          *journal.MemoryPool
	items               []ContextItem
	itemCounter         uint64
	currentGroupID      string
	projectionRev       uint64
	sourceCursor        int64
	historyOnly         bool
	appliedDeliveries   []string
	ownedArtifacts      map[string]bool
	offloadThreshold    int
	offloadPreviewBytes int
	allowHandover       bool
	verifyCompaction    bool
	compactionMu        sync.Mutex
	pendingSchedules    []journal.CompactionSchedule
	stats               journal.CompactionStats
	lastEpisodeLevel    string
	lastEpisodeStatus   journal.CompactionStatus
	lastEpisodeReason   string
	noProgressCycles    int
	l3Exhausted         bool
	lastL1Revision      uint64
	lastL1Ineffective   bool
	frozen              bool
	handoverEmitted     bool
	lastOverflowDigest  string
	lastDispatchedReq   provider.CompletionRequest
}

// New validates completed history before opening a real user turn. Internal
// notices cannot enter via a synthetic RoleUser: only New creates a user turn.
func New(input Input, p provider.Provider) (*Engine, error) {
	if err := protocol.ValidateHistory(input.History); err != nil {
		return nil, err
	}
	if input.MaxBytes < 0 || input.MaxBytes > DefaultBytes || input.TokenCap < 0 || input.TokenCap > MaxExplicitInputTokens {
		return nil, errors.New("invalid context limits")
	}
	maxBytes := input.MaxBytes
	if maxBytes == 0 {
		maxBytes = DefaultBytes
	}
	c := provider.Capabilities{}
	cap := UnknownModelInputTokens
	if pp, ok := p.(provider.CapabilityProvider); ok {
		c = pp.Capabilities()
	}
	if c.Window > 0 || c.Input > 0 {
		// NewBudget applies the smaller of input and window minus generation.
		cap = max(c.Window, c.Input)
	}
	if input.TokenCap > 0 {
		cap = input.TokenCap
	}
	b, err := NewBudget(c, cap, InputTokenMargin)
	if err != nil {
		return nil, err
	}
	req := Build(input, !input.HistoryOnly)
	scope := journal.RecordScope{
		SessionID: input.SessionID,
		TaskID:    input.TaskID,
		AgentID:   input.AgentID,
	}
	e := &Engine{
		request:             req,
		v1Messages:          protocol.CloneMessages(req.Messages),
		byteLimit:           maxBytes,
		budget:              b,
		caps:                c,
		backend:             p,
		turn:                1,
		revision:            1,
		allowRemoteCount:    input.AllowRemoteCount,
		runID:               rand.Text(),
		seenCalls:           make(map[string]bool),
		scope:               scope,
		agentJournal:        input.AgentJournal,
		budgetJournal:       input.BudgetJournal,
		memoryPool:          input.MemoryPool,
		ownedArtifacts:      make(map[string]bool),
		offloadThreshold:    input.OffloadThreshold,
		offloadPreviewBytes: input.OffloadPreviewBytes,
		allowHandover:       input.AllowHandover,
		verifyCompaction:    input.VerifyCompaction,
	}
	if input.Instructions != "" {
		e.prefix = 1
		e.items = append(e.items, ContextItem{
			ID:         "policy:root",
			Origin:     protocol.OriginLocal,
			Scope:      e.scopeString(),
			Version:    1,
			Protection: ProtectionHard,
			Kind:       ItemPolicy,
			Message:    provider.Message{Role: provider.RoleSystem, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: input.Instructions}}},
		})
	}
	historyStream := input.SessionID
	if historyStream == "" {
		historyStream = e.runID + ":history"
	}
	var histGroup string
	for i, m := range input.History {
		hasCalls := false
		for _, b := range m.Content {
			if b.Kind == provider.ContentToolCall {
				e.seenCalls[b.Call.ID] = true
				hasCalls = true
			}
		}
		origin := protocol.OriginModel
		kind := ItemAssistant
		prot := ProtectionOrdinary
		group := ""
		switch m.Role {
		case provider.RoleUser:
			if i > 0 {
				e.turn++
			}
			origin = protocol.OriginUser
			kind = ItemUserInput
			prot = ProtectionHard // Protect all accepted unresolved original user text verbatim.
			histGroup = ""
		case provider.RoleAssistant:
			if hasCalls {
				histGroup = fmt.Sprintf("hist-group-%d", i+1)
				group = histGroup
			} else {
				histGroup = ""
			}
		case provider.RoleTool:
			origin = protocol.OriginTool
			kind = ItemToolResult
			group = histGroup
		}
		e.events = append(e.events, protocol.EventIdentity{
			ID:          protocol.EventID{Stream: historyStream, Sequence: uint64(i + 1)},
			LogicalTurn: e.turn,
			Origin:      origin,
			Committed:   input.SessionID != "",
		})
		e.items = append(e.items, ContextItem{
			ID:         fmt.Sprintf("hist-%d", i+1),
			Origin:     origin,
			Scope:      e.scopeString(),
			Version:    1,
			Protection: prot,
			Kind:       kind,
			Message:    protocol.CloneMessages([]provider.Message{m})[0],
			GroupID:    group,
		})
	}
	e.historyOnly = input.HistoryOnly
	if !e.historyOnly {
		if len(input.History) > 0 {
			e.turn++
		}
		e.record(protocol.OriginUser)
		promptID := fmt.Sprintf("user-%d", e.nextItemSeq())
		if input.TaskID != "" {
			promptID = "input:" + input.TaskID
		}
		e.items = append(e.items, ContextItem{
			ID:          promptID,
			Origin:      protocol.OriginUser,
			Scope:       e.scopeString(),
			RecoveryRef: "input-" + input.TaskID,
			Version:     1,
			Protection:  ProtectionHard,
			Kind:        ItemUserInput,
			Message:     provider.UserMessage(input.Prompt),
		})
	}
	e.turnStart = e.prefix + len(input.History)

	// Restore durable episode/anti-thrash/schedule state if an agent journal is attached.
	if e.agentJournal != nil && e.scope.Valid() {
		if e.agentJournal.IsBlocked() {
			e.frozen = true
		} else if input.SummaryTaskID != "" {
			if err := e.restoreSessionSummary(input); err != nil {
				return nil, err
			}
		}
		if commit, ok := e.agentJournal.LatestProjectionCommit(e.scope); ok {
			e.projectionRev = commit.Revision
			e.sourceCursor = commit.SourceCursor
		}
		e.pendingSchedules = e.agentJournal.PendingSchedules(e.scope)
		e.stats = e.agentJournal.CompactionStats(e.scope)
		if ep, ok := e.agentJournal.LastEpisode(e.scope); ok {
			e.lastEpisodeLevel = ep.Level
			e.lastEpisodeStatus = ep.Status
			e.lastEpisodeReason = ep.Reason
			e.noProgressCycles = ep.NoProgressCycles
			e.l3Exhausted = ep.L3Exhausted
		}
	}
	return e, nil
}

func (e *Engine) nextItemSeq() uint64 {
	e.itemCounter++
	return e.itemCounter
}

func (e *Engine) scopeString() string {
	if e.scope.Valid() {
		return e.scope.SessionID + "/" + e.scope.TaskID + "/" + e.scope.AgentID
	}
	return e.runID
}

func (e *Engine) providerModel() string {
	if e.caps.Dialect != "" || e.caps.Model != "" {
		return e.caps.Dialect + "/" + e.caps.Model
	}
	return ""
}

// Build is the shared normalized construction, also used by diagnostic previews.
func Build(input Input, includePrompt bool) provider.CompletionRequest {
	req := provider.CompletionRequest{Tools: slices.Clone(input.Tools)}
	if input.Instructions != "" {
		req.Messages = append(req.Messages, provider.Message{Role: provider.RoleSystem, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: input.Instructions}}})
	}
	req.Messages = append(req.Messages, protocol.CloneMessages(input.History)...)
	if includePrompt {
		req.Messages = append(req.Messages, provider.UserMessage(input.Prompt))
	}
	return req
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
	cloned := protocol.CloneMessages([]provider.Message{m})[0]
	e.request.Messages = append(e.request.Messages, cloned)
	e.v1Messages = append(e.v1Messages, protocol.CloneMessages([]provider.Message{m})[0])
	e.record(protocol.OriginModel)
	groupID := ""
	if len(pending) > 0 {
		groupID = fmt.Sprintf("group-%d", e.nextItemSeq())
		e.currentGroupID = groupID
	} else {
		e.currentGroupID = ""
	}
	e.items = append(e.items, ContextItem{
		ID:         fmt.Sprintf("asst-%d", e.nextItemSeq()),
		Origin:     protocol.OriginModel,
		Scope:      e.scopeString(),
		Version:    1,
		Protection: ProtectionOrdinary,
		Kind:       ItemAssistant,
		Message:    cloned,
		GroupID:    groupID,
	})
	for _, id := range pending {
		e.seenCalls[id] = true
	}
	e.responsePending = false
	e.pending = pending
	e.closed = finish == provider.FinishStop
	e.lastL1Ineffective = false
	e.revision++
	return nil
}

func (e *Engine) AppendTool(r provider.ToolResult) error {
	return e.AppendToolWithMeta(r, ToolResultMeta{})
}

// AppendToolWithMeta admits a tool result into the active projection. When a
// durable AgentJournal is attached, L0 ingress hygiene (dedup, supersede,
// artifact offload) is applied before admitting to the projection.
func (e *Engine) AppendToolWithMeta(r provider.ToolResult, meta ToolResultMeta) error {
	if e.closed || len(e.pending) == 0 || e.pending[0] != r.CallID {
		return errors.New("unmatched logical turn tool result")
	}
	rawMsg := provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: r}}}
	if e.agentJournal != nil {
		item, err := e.applyL0(r, meta)
		if err != nil {
			return err
		}
		if item.ArtifactID != "" {
			e.ownedArtifacts[item.ArtifactID] = true
		}
		e.items = append(e.items, item)
		e.request.Messages = append(e.request.Messages, protocol.CloneMessages([]provider.Message{item.Message})[0])
		// Genuinely new non-duplicate evidence resets L3 exhaustion & no-progress counter.
		if !strings.HasPrefix(itemText(item.Message), "[unchanged observation ") {
			e.l3Exhausted = false
			if e.noProgressCycles > 0 {
				e.noProgressCycles = 0
			}
		}
		e.lastL1Ineffective = false
		// If L0 offloaded or superseded an earlier observation, commit the projection atomically.
		if item.Offloaded {
			e.countedMessages = 0
			e.normalizedBytes = 0
		}
	} else {
		e.request.Messages = append(e.request.Messages, rawMsg)
		e.items = append(e.items, ContextItem{
			ID:              fmt.Sprintf("tool-%d", e.nextItemSeq()),
			Origin:          protocol.OriginTool,
			Scope:           e.scopeString(),
			RecoveryRef:     meta.RecordID,
			ArtifactID:      meta.ArtifactID,
			ArtifactBytes:   meta.ArtifactBytes,
			Version:         1,
			Protection:      ProtectionOrdinary,
			Kind:            ItemToolResult,
			Message:         rawMsg,
			FailureEvidence: r.IsError,
			GroupID:         e.currentGroupID,
			SourceSeq:       meta.SourceSeq,
			ToolName:        meta.ToolName,
			SideEffecting:   meta.SideEffecting,
		})
	}
	e.v1Messages = append(e.v1Messages, rawMsg)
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
	return protocol.CloneMessages(e.v1Messages[e.prefix:]), nil
}

// Bytes measures only the newly appended suffix after the initial full
// measurement. Engine exclusively owns the normalized request; its tools and
// existing messages never change except across full projection revisions (which
// reset countedMessages to 0).
func (e *Engine) Bytes() (int, error) {
	if e.countedMessages == 0 {
		total, err := Measure(e.request)
		if err != nil {
			return 0, err
		}
		e.normalizedBytes, e.countedMessages = total, len(e.request.Messages)
		return total, nil
	}
	total := e.normalizedBytes
	for _, msg := range e.request.Messages[e.countedMessages:] {
		data, err := json.Marshal(msg)
		if err != nil {
			return 0, err
		}
		total += 1 + len(data)
	}
	e.normalizedBytes, e.countedMessages = total, len(e.request.Messages)
	return total, nil
}
func (e *Engine) Snapshot() Snapshot { return e.snapshot }

// MarkProviderOverflow records the exact digest of the last dispatched request
// that triggered a provider context overflow so it is never resent unchanged,
// and reopens the current boundary for mandatory reduction.
func (e *Engine) MarkProviderOverflow() {
	if len(e.lastDispatchedReq.Messages) > 0 {
		e.lastOverflowDigest = requestDigest(e.lastDispatchedReq)
	}
	e.responsePending = false
	e.dispatchedRevision = 0
}

// Prepare is the runtime admission path. When backed by a durable AgentJournal,
// it executes automatic Pressure/Critical reduction (L1/L2/L3/L4) with floor F
// and headroom H enforcement before admitting the frozen wire candidate.
func (e *Engine) Prepare(ctx context.Context) (provider.Prepared, error) {
	prepared, _, err := e.PrepareWithReduction(ctx)
	return prepared, err
}

// PrepareWithReduction runs durable reduction if needed and returns any notice
// (reduction summary or floor warning) alongside the frozen prepared request.
func (e *Engine) PrepareWithReduction(ctx context.Context) (provider.Prepared, PrepareNotice, error) {
	var notice PrepareNotice
	if err := ctx.Err(); err != nil {
		return nil, notice, err
	}
	if e.frozen {
		return nil, notice, ErrProjectionFrozen
	}
	if e.closed || len(e.pending) != 0 || e.turnStart >= len(e.v1Messages) || e.dispatchedRevision == e.revision {
		return nil, notice, errors.New("unsafe logical turn boundary")
	}

	if e.agentJournal != nil {
		if err := e.reduceIfNeeded(ctx, &notice); err != nil {
			return nil, notice, err
		}
	}

	prepared, err := e.prepareFrozen(ctx)
	if err != nil {
		return nil, notice, err
	}
	return prepared, notice, nil
}

func (e *Engine) reduceIfNeeded(ctx context.Context, notice *PrepareNotice) error {
	B := e.budget.Hard
	H := Headroom(B)
	_, U, err := measureRequestEstimate(e.request, e.backend)
	if err != nil {
		return err
	}
	F, err := e.MeasureFloor()
	if err != nil {
		return err
	}
	e.snapshot.Floor = F
	e.snapshot.Headroom = H

	// Check if an identical request already overflowed at the provider.
	currentDigest := requestDigest(e.request)
	unchangedOverflow := e.lastOverflowDigest != "" && currentDigest == e.lastOverflowDigest

	// Pressure path (L1 deterministic reclamation toward Drain).
	if !unchangedOverflow && U >= e.budget.Pressure && U < e.budget.Critical && U+H <= B {
		if reclaimed, before, after, rErr := e.ReclaimL1(); rErr != nil {
			return rErr
		} else if reclaimed {
			notice.Reduced = true
			notice.Level = "L1"
			notice.BeforeTokens = before
			notice.AfterTokens = after
			notice.Reason = "deterministic L1 reclamation toward drain"
			U = after
		}
		return nil
	}

	// Below Critical and safely within B - H (and not an unchanged provider overflow).
	if !unchangedOverflow && U < e.budget.Critical && U+H <= B {
		return nil
	}

	// Critical / Overflow path!
	// Rule: If F >= Critical && F + H <= B, allow one ordinary inference at a time
	// with U + H <= B and a warning (unless this exact request already overflowed).
	if !unchangedOverflow && F >= e.budget.Critical && F+H <= B && U+H <= B {
		notice.FloorWarning = true
		notice.Warning = fmt.Sprintf("mandatory context floor (%d) is at or above critical (%d); admitting one inference within headroom (%d + %d <= %d)", F, e.budget.Critical, U, H, B)
		return nil
	}

	// First try cheap deterministic L1 reclamation if applicable.
	if reclaimed, before, after, rErr := e.ReclaimL1(); rErr != nil {
		return rErr
	} else if reclaimed {
		notice.Reduced = true
		notice.Level = "L1"
		notice.BeforeTokens = before
		notice.AfterTokens = after
		notice.Reason = "L1 reclamation under critical pressure"
		U = after
		if !unchangedOverflow && U < e.budget.Critical && U+H <= B {
			return nil
		}
		if !unchangedOverflow && F >= e.budget.Critical && F+H <= B && U+H <= B {
			notice.FloorWarning = true
			notice.Warning = "mandatory floor >= critical; admitting one inference after L1"
			return nil
		}
	}

	// If mandatory floor itself exceeds B - H, L2 cannot drop hard-protected items;
	// try L3 once if non-floor items exist, otherwise L4 recoverable stop.
	if F+H > B {
		if !e.l3Exhausted {
			out, l3Err := e.ReconstructL3(ctx, "mandatory floor exceeds budget minus headroom", nil)
			if l3Err != nil {
				return l3Err
			}
			if out.Status == journal.CompactionCompleted && out.AfterTokens+H <= B {
				notice.Reduced = true
				notice.Level = "L3"
				notice.BeforeTokens = out.BeforeTokens
				notice.AfterTokens = out.AfterTokens
				notice.Reason = out.Reason
				return nil
			}
		}
		return e.BuildRecoverableStop(ctx, []string{
			fmt.Sprintf("mandatory floor + headroom exceeds hard budget (%d + %d > %d)", F, H, B),
		}, nil, e.allowHandover)
	}

	// Anti-thrash: after 2 no-progress compact/retrieve cycles, warn and escalate directly to L3.
	if e.noProgressCycles < MaxNoProgressCycles {
		out, cErr := e.Compact(ctx, CompactionRequest{
			Origin:         journal.CompactionMandatory,
			VerifySemantic: e.verifyCompaction,
		})
		if cErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return cErr
		}
		if out.Status == journal.CompactionCompleted && out.AfterTokens+H <= B && requestDigest(e.request) != e.lastOverflowDigest {
			notice.Reduced = true
			notice.Level = out.Level
			notice.BeforeTokens = out.BeforeTokens
			notice.AfterTokens = out.AfterTokens
			notice.Reason = out.Reason
			e.lastOverflowDigest = ""
			return nil
		}
	} else {
		notice.Warning = fmt.Sprintf("escalating to deterministic L3 after %d no-progress reduction cycles", e.noProgressCycles)
	}

	// Escalate to L3 deterministic portable reconstruction if not yet exhausted.
	if !e.l3Exhausted {
		out, l3Err := e.ReconstructL3(ctx, "critical escalation to deterministic L3", nil)
		if l3Err != nil {
			return l3Err
		}
		if out.Status == journal.CompactionCompleted && out.AfterTokens+H <= B && requestDigest(e.request) != e.lastOverflowDigest {
			notice.Reduced = true
			notice.Level = "L3"
			notice.BeforeTokens = out.BeforeTokens
			notice.AfterTokens = out.AfterTokens
			notice.Reason = out.Reason
			e.lastOverflowDigest = ""
			return nil
		}
	}

	// L4 Recoverable Stop: never resend an unchanged overflowing request.
	failedChecks := []string{
		fmt.Sprintf("context reduction exhausted (tokens=%d floor=%d headroom=%d hard=%d)", U, F, H, B),
	}
	if unchangedOverflow {
		failedChecks = append(failedChecks, "refused unchanged overflow resend")
	}
	return e.BuildRecoverableStop(ctx, failedChecks, nil, e.allowHandover)
}

func (e *Engine) prepareFrozen(ctx context.Context) (provider.Prepared, error) {
	n, err := e.Bytes()
	if err != nil {
		return nil, err
	}
	e.snapshot.LogicalTurn, e.snapshot.Revision = e.turn, e.revision
	e.snapshot.Tokens = 0
	e.snapshot.Headroom = Headroom(e.budget.Hard)
	e.snapshot.Messages, e.snapshot.Bytes, e.snapshot.Budget = len(e.request.Messages), n, e.budget
	if n > e.byteLimit {
		return nil, &Limit{Kind: "bytes", Used: n, Bound: e.byteLimit}
	}
	if e.backend == nil {
		return nil, errors.New("agent has no provider")
	}
	req := provider.CompletionRequest{Messages: protocol.CloneMessages(e.request.Messages), Tools: slices.Clone(e.request.Tools)}
	if e.lastOverflowDigest != "" && requestDigest(req) == e.lastOverflowDigest {
		return nil, e.BuildRecoverableStop(ctx, []string{"refused unchanged overflow resend"}, nil, e.allowHandover)
	}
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
	return &revisionPrepared{owner: e, revision: e.revision, inner: prepared, req: req}, nil
}

// ReservationTokens estimates an upper bound for the prepared model call.
func (e *Engine) ReservationTokens(prepared provider.Prepared) (int64, error) {
	if e.caps.Generation <= 0 {
		return 0, errors.New("token budget requires a known generation allowance")
	}
	input := int64(max(e.snapshot.Tokens, prepared.WireBytes())) + InputTokenMargin
	if int64(e.caps.Generation) > math.MaxInt64-input {
		return 0, errors.New("model token reservation exceeds supported range")
	}
	return input + int64(e.caps.Generation), nil
}

type revisionPrepared struct {
	owner    *Engine
	revision uint64
	inner    provider.Prepared
	req      provider.CompletionRequest
	sent     bool
}

func (p *revisionPrepared) WireBytes() int { return p.inner.WireBytes() }
func (p *revisionPrepared) Send(ctx context.Context) (provider.Stream, error) {
	if p.sent || p.owner.revision != p.revision || p.owner.dispatchedRevision == p.revision {
		return nil, errors.New("stale or already dispatched request")
	}
	p.sent = true
	p.owner.dispatchedRevision = p.revision
	p.owner.lastDispatchedReq = p.req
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

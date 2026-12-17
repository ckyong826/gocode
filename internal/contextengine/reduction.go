package contextengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

// ReductionLevel identifies the Phase 2A.2 context reduction tier.
type ReductionLevel string

const (
	LevelL0 ReductionLevel = "L0"
	LevelL1 ReductionLevel = "L1"
	LevelL2 ReductionLevel = "L2"
	LevelL3 ReductionLevel = "L3"
	LevelL4 ReductionLevel = "L4"
)

// ReductionStatus reports the diagnostic outcome of a reduction attempt.
type ReductionStatus string

const (
	StatusScheduled ReductionStatus = "scheduled"
	StatusCompleted ReductionStatus = "completed"
	StatusNoBenefit ReductionStatus = "no benefit"
	StatusFailed    ReductionStatus = "failed"
	StatusCancelled ReductionStatus = "cancelled"
)

// CompactionTrigger classifies how an L2 compaction request originated.
type CompactionTrigger string

const (
	TriggerManual    CompactionTrigger = "manual"
	TriggerModel     CompactionTrigger = "model"
	TriggerMandatory CompactionTrigger = "mandatory"
)

// PressureAction is the decision produced by EvaluatePressure using direct
// floor F and headroom H = ceil(5% B).
type PressureAction string

const (
	ActionNone                PressureAction = "none"
	ActionL1Reclaim           PressureAction = "l1_reclaim"
	ActionL2Compact           PressureAction = "l2_compact"
	ActionL3Reconstruct       PressureAction = "l3_reconstruct"
	ActionWarnSingleInference PressureAction = "warn_single_inference"
	ActionL4Stop              PressureAction = "l4_stop"
)

// CompactionToolName is the reserved exclusive tool name for model-requested
// compaction. Mixed batches containing this tool and any other tool are
// rejected with one correlated outcome each.
const CompactionToolName = "compact_context"

const (
	DefaultOffloadThresholdBytes = 16 << 10 // 16 KiB inline tool payload cap before L0 offload
	DefaultPreviewBytes          = 512      // Bounded inline preview for offloaded artifacts
	DefaultRecentRetentionCount  = 4        // Recent non-protected items retained during L1
	MaxSemanticGenerations       = 3        // Total native/chunk/retry generations per episode
	MaxSemanticVerifications     = 1        // At most one optional verification per episode
	MaxNoProgressCycles          = 2        // Escalate after two no-progress compact/retrieve cycles
)

// Headroom returns H = ceil(5% * B), minimum 1 for positive budgets.
func Headroom(budget int) int {
	if budget <= 0 {
		return 0
	}
	return (budget*5 + 99) / 100
}

// MeasureFloor directly measures mandatory floor F (policy, hard-protected
// verbatim user text, active protocol obligations, and tool schemas).
func MeasureFloor(items []Item, tools []provider.ToolDefinition) (int, error) {
	req := provider.CompletionRequest{Tools: slices.Clone(tools)}
	for _, it := range items {
		if it.Protection == ProtectionHard {
			req.Messages = append(req.Messages, protocol.CloneMessages([]provider.Message{it.Message})[0])
		}
	}
	return Measure(req)
}

// EvaluatePressure determines the next reduction or dispatch action from
// current occupancy U, mandatory floor F, and budget B.
func EvaluatePressure(used, floor int, budget Budget) (PressureAction, string) {
	h := Headroom(budget.Hard)
	if floor >= budget.Critical {
		if floor+h <= budget.Hard && used+h <= budget.Hard {
			return ActionWarnSingleInference, "mandatory floor reached critical threshold; allowing one ordinary inference with headroom warning"
		}
		if floor+h > budget.Hard {
			return ActionL4Stop, "mandatory floor plus headroom exceeds usable budget; recoverable stop required"
		}
		return ActionL3Reconstruct, "floor at critical and current usage exceeds headroom; attempting deterministic L3 reconstruction"
	}
	if used >= budget.Critical {
		return ActionL2Compact, "occupancy reached critical threshold"
	}
	if used >= budget.Pressure {
		return ActionL1Reclaim, "occupancy reached pressure threshold"
	}
	return ActionNone, "within normal budget"
}

// NativeCompactor is an optional provider interface used ONLY when
// Capabilities().CanCompact is true on the actual configured adapter.
type NativeCompactor interface {
	Compact(ctx context.Context, req CompactionRequest) (CompactionCandidate, error)
}

// SemanticVerifier is an optional post-candidate check. It can reject a poor
// summary but can NEVER override structural validation gates.
type SemanticVerifier interface {
	Verify(ctx context.Context, req CompactionRequest, candidate CompactionCandidate) error
}

// CompactionRequest carries bounded, sanitized source material for L2.
// Provider-private reasoning blocks are stripped before generic fallback.
type CompactionRequest struct {
	EpisodeID       string
	Focus           string
	MaxOutputTokens int
	Messages        []provider.Message
	SourceRefs      []string
}

// CompactionCandidate is the output of either native compaction or anchored
// generic fallback before structural validation.
type CompactionCandidate struct {
	Summary       string
	CoveredRefs   []string
	OutputTokens  int
	Native        bool
	Truncated     bool
	Malformed     bool
	ProviderError error
}

// CompactionReceipt is one durable scheduled receipt emitted for a valid
// exclusive compaction request.
type CompactionReceipt struct {
	ScheduleID string
	Trigger    CompactionTrigger
	Focus      string
	CallID     string
	Status     ReductionStatus
}

// BatchOutcome is the correlated tool result emitted when a mixed
// compaction+tool batch is rejected.
type BatchOutcome struct {
	CallID  string
	Status  ReductionStatus
	Content string
}

// ReductionResult summarizes the outcome of an L0–L4 reduction pass.
type ReductionResult struct {
	Level        ReductionLevel
	Status       ReductionStatus
	BeforeBytes  int
	AfterBytes   int
	Reclaimed    int
	NewRevision  uint64
	EpisodeID    string
	Reason       string
	Warning      string
	Handover     *RecoverableStop
	SatisfiedIDs []string
}

// RecoverableStop is the deterministic L4 stop payload (never external undo).
type RecoverableStop struct {
	TaskStatus          string
	UnknownEffects      []string
	FailedChecks        []string
	EvidenceIDs         []string
	PendingInstructions []string
	ResumeOptions       []string
	HandoverSummary     string
}

// Diagnostics exposes /context and /compact diagnostic state.
type Diagnostics struct {
	LastStatus       ReductionStatus
	LastLevel        ReductionLevel
	LastReason       string
	Floor            int
	Headroom         int
	Reserve          int
	Budget           Budget
	ActiveItems      int
	OffloadedItems   int
	SupersededItems  int
	NoProgressCycles int
	Episodes         int
}

// Reducer coordinates L0–L4 context reduction, exclusive L2 scheduling,
// episode persistence, and /compact + /context diagnostics.
type Reducer struct {
	projection       *Projection
	journal          *journal.Journal
	limits           journal.Limits
	budget           Budget
	tools            []provider.ToolDefinition
	caps             provider.Capabilities
	nativeCompactor  NativeCompactor
	genericFallback  func(ctx context.Context, req CompactionRequest) (CompactionCandidate, error)
	verifier         SemanticVerifier
	offloadThreshold int
	previewBytes     int
	recentRetention  int
	reserve          int

	// L0 content tracking: contentKey -> latest item ID and content hash
	latestByKey map[string]struct {
		itemID string
		hash   string
	}
	// L1 suppression: revision at which last ineffective L1 ran
	lastIneffectiveL1Rev uint64
	// L2 exclusive scheduling queue (coalesced preserving all schedule IDs)
	pendingSchedules []CompactionReceipt
	// Episode & no-progress tracking persisted across restart/provider switch
	episodeCounter   int
	noProgressCycles int
	ineffectiveL3    bool
	lastStatus       ReductionStatus
	lastLevel        ReductionLevel
	lastReason       string
}

// ReducerConfig configures a Reducer.
type ReducerConfig struct {
	Projection       *Projection
	Journal          *journal.Journal
	Limits           journal.Limits
	Budget           Budget
	Tools            []provider.ToolDefinition
	Capabilities     provider.Capabilities
	NativeCompactor  NativeCompactor
	GenericFallback  func(ctx context.Context, req CompactionRequest) (CompactionCandidate, error)
	Verifier         SemanticVerifier
	OffloadThreshold int
	PreviewBytes     int
	RecentRetention  int
	Reserve          int
}

// NewReducer builds a Reducer and restores prior episode counters from j when
// present so suppression survives restarts and provider switches.
func NewReducer(cfg ReducerConfig) (*Reducer, error) {
	if cfg.Projection == nil {
		return nil, errors.New("projection is required")
	}
	limits := cfg.Limits
	if limits == (journal.Limits{}) {
		limits = journal.DefaultLimits()
	}
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	offload := cfg.OffloadThreshold
	if offload <= 0 {
		offload = DefaultOffloadThresholdBytes
	}
	preview := cfg.PreviewBytes
	if preview <= 0 {
		preview = DefaultPreviewBytes
	}
	recent := cfg.RecentRetention
	if recent <= 0 {
		recent = DefaultRecentRetentionCount
	}
	reserve := cfg.Reserve
	if reserve <= 0 {
		reserve = Headroom(cfg.Budget.Hard)
	}
	r := &Reducer{
		projection:       cfg.Projection,
		journal:          cfg.Journal,
		limits:           limits,
		budget:           cfg.Budget,
		tools:            slices.Clone(cfg.Tools),
		caps:             cfg.Capabilities,
		nativeCompactor:  cfg.NativeCompactor,
		genericFallback:  cfg.GenericFallback,
		verifier:         cfg.Verifier,
		offloadThreshold: offload,
		previewBytes:     preview,
		recentRetention:  recent,
		reserve:          reserve,
		latestByKey: make(map[string]struct {
			itemID string
			hash   string
		}),
	}
	if cfg.Journal != nil {
		eps := cfg.Journal.CompactionEpisodes()
		r.episodeCounter = len(eps)
		if len(eps) > 0 {
			last := eps[len(eps)-1]
			r.noProgressCycles = last.NoProgressCycles
			r.lastStatus = ReductionStatus(last.EpisodeStatus)
			r.lastReason = last.Reason
		}
	}
	return r, nil
}

// ApplyL0ToolResult applies L0 deduplication, superseding, and oversized
// offloading before admitting a tool result into the active projection.
// When forceFresh is true, an unchanged read is allowed as a fresh reread.
func (r *Reducer) ApplyL0ToolResult(itemID, callID, contentKey, content string, isError, forceFresh bool) (provider.ToolResult, Item, error) {
	sum := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(sum[:])

	// Deduplicate trusted unchanged content/path/range unless fresh reread requested.
	if contentKey != "" && !forceFresh {
		if prev, ok := r.latestByKey[contentKey]; ok {
			if prev.hash == hash {
				dedupText := fmt.Sprintf("[L0 deduplicated: unchanged content for %s; see item %s (%d bytes)]", contentKey, prev.itemID, len(content))
				res := provider.ToolResult{CallID: callID, Content: dedupText}
				item := Item{
					ID:            itemID,
					Origin:        protocol.OriginTool,
					RecoveryRef:   prev.itemID,
					Version:       1,
					Protection:    ProtectionNone,
					ContentKey:    contentKey,
					ContentHash:   hash,
					CallID:        callID,
					OriginalBytes: len(content),
					IsError:       isError,
					Message: provider.Message{
						Role:    provider.RoleTool,
						Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: res}},
					},
				}
				return res, item, nil
			}
			// Mark older version superseded without rewriting journal history.
			for i := range r.projection.items {
				if r.projection.items[i].ID == prev.itemID {
					r.projection.items[i].Superseded = true
					break
				}
			}
		}
	}

	outContent := content
	offloaded := false
	truncated := false
	artifactID := ""
	recoveryRef := itemID

	// Offload oversized captured data to durable artifact storage before admitting.
	if len(content) > r.offloadThreshold && r.journal != nil {
		meta, err := r.journal.PutArtifact("item:"+itemID, []byte(content))
		if err != nil {
			return provider.ToolResult{}, Item{}, err
		}
		artifactID = meta.ID
		recoveryRef = meta.ID
		offloaded = true
		truncated = true
		preview := content
		if len(preview) > r.previewBytes {
			preview = preview[:r.previewBytes]
		}
		status := "ok"
		if isError {
			status = "error"
		}
		outContent = fmt.Sprintf(
			"[L0 offloaded artifact=%s size=%d bytes status=%s truncated=true; recover via artifact lookup, do not rerun effectful tool]\n%s",
			artifactID, len(content), status, preview,
		)
	}

	protection := ProtectionNone
	if isError {
		protection = ProtectionSoft
	}
	res := provider.ToolResult{CallID: callID, Content: outContent}
	item := Item{
		ID:            itemID,
		Origin:        protocol.OriginTool,
		RecoveryRef:   recoveryRef,
		Version:       1,
		Protection:    protection,
		ContentKey:    contentKey,
		ContentHash:   hash,
		CallID:        callID,
		Offloaded:     offloaded,
		ArtifactID:    artifactID,
		OriginalBytes: len(content),
		Truncated:     truncated,
		IsError:       isError,
		Message: provider.Message{
			Role:    provider.RoleTool,
			Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: res}},
		},
	}
	if contentKey != "" {
		r.latestByKey[contentKey] = struct {
			itemID string
			hash   string
		}{itemID: itemID, hash: hash}
	}
	r.ineffectiveL3 = false
	return res, item, nil
}

// ReclaimL1 deterministically reclaims redundant or recoverable superseded and
// offloaded items toward the drain threshold while preserving recent items,
// hard/soft-protected items, failure evidence, and complete protocol groups.
func (r *Reducer) ReclaimL1() (ReductionResult, error) {
	if r.projection.Frozen() {
		return ReductionResult{}, ErrProjectionFrozen
	}
	if r.lastIneffectiveL1Rev == r.projection.Revision() {
		r.recordDiag(LevelL1, StatusNoBenefit, "suppressed until projection changes")
		return ReductionResult{
			Level:  LevelL1,
			Status: StatusNoBenefit,
			Reason: "suppressed until projection changes",
		}, nil
	}

	items := r.projection.Items()
	before, err := Measure(provider.CompletionRequest{Messages: r.projection.Messages(), Tools: r.tools})
	if err != nil {
		return ReductionResult{}, err
	}

	cutoff := len(items) - r.recentRetention
	if cutoff < 0 {
		cutoff = 0
	}

	reclaimed := 0
	next := make([]Item, 0, len(items))
	for i, it := range items {
		reclaimable := i < cutoff &&
			it.Protection == ProtectionNone &&
			!it.IsError &&
			(it.Superseded || it.Offloaded) &&
			it.RecoveryRef != "" &&
			it.Message.Role == provider.RoleTool

		if reclaimable && before > r.budget.Drain {
			placeholder := fmt.Sprintf("[L1 reclaimed ref=%s orig=%dB]", it.RecoveryRef, it.OriginalBytes)
			if len(it.Message.Content) == 1 && it.Message.Content[0].Kind == provider.ContentToolResult &&
				len(placeholder) < len(it.Message.Content[0].Result.Content) {
				it.Message.Content[0].Result.Content = placeholder
				it.Truncated = true
				reclaimed++
			}
		}
		next = append(next, it)
	}

	if reclaimed == 0 {
		r.lastIneffectiveL1Rev = r.projection.Revision()
		r.recordDiag(LevelL1, StatusNoBenefit, "no reclaimable superseded or offloaded items")
		return ReductionResult{
			Level:       LevelL1,
			Status:      StatusNoBenefit,
			BeforeBytes: before,
			AfterBytes:  before,
			Reason:      "no reclaimable superseded or offloaded items",
		}, nil
	}

	nextMsgs := make([]provider.Message, 0, len(next))
	for _, it := range next {
		nextMsgs = append(nextMsgs, it.Message)
	}
	after, err := Measure(provider.CompletionRequest{Messages: nextMsgs, Tools: r.tools})
	if err != nil {
		return ReductionResult{}, err
	}
	if after >= before {
		r.lastIneffectiveL1Rev = r.projection.Revision()
		r.recordDiag(LevelL1, StatusNoBenefit, "reclamation did not reduce size")
		return ReductionResult{
			Level:       LevelL1,
			Status:      StatusNoBenefit,
			BeforeBytes: before,
			AfterBytes:  after,
			Reason:      "reclamation did not reduce size",
		}, nil
	}

	newRev := r.projection.Revision() + 1
	if err := r.projection.Commit(ProjectionCommit{
		BaseRevision: r.projection.Revision(),
		Revision:     newRev,
		SourceCursor: r.projection.SourceCursor(),
		Items:        next,
		Reason:       "L1 deterministic reclamation",
	}); err != nil {
		return ReductionResult{}, err
	}
	r.recordDiag(LevelL1, StatusCompleted, fmt.Sprintf("reclaimed %d items", reclaimed))
	return ReductionResult{
		Level:       LevelL1,
		Status:      StatusCompleted,
		BeforeBytes: before,
		AfterBytes:  after,
		Reclaimed:   reclaimed,
		NewRevision: newRev,
		Reason:      fmt.Sprintf("reclaimed %d items", reclaimed),
	}, nil
}

// ScheduleModelToolBatch enforces L2's exclusive compaction scheduler rule:
// a mixed batch containing compact_context alongside any other tool call is
// rejected with one correlated outcome per call. A valid exclusive call
// receives one scheduled receipt and coalesces with any pending schedules.
func (r *Reducer) ScheduleModelToolBatch(calls []provider.ToolCall, focus string) (accepted bool, receipt CompactionReceipt, rejected []BatchOutcome) {
	hasCompact := false
	for _, c := range calls {
		if c.Name == CompactionToolName {
			hasCompact = true
			break
		}
	}
	if !hasCompact {
		return false, CompactionReceipt{}, nil
	}
	if len(calls) > 1 {
		outcomes := make([]BatchOutcome, 0, len(calls))
		for _, c := range calls {
			outcomes = append(outcomes, BatchOutcome{
				CallID:  c.ID,
				Status:  StatusFailed,
				Content: "rejected: compact_context must be called exclusively without other tools in the same batch",
			})
		}
		r.recordDiag(LevelL2, StatusFailed, "mixed compaction/tool batch rejected")
		return false, CompactionReceipt{}, outcomes
	}
	rec := r.ScheduleCompaction(TriggerModel, focus, calls[0].ID)
	return true, rec, nil
}

// ScheduleCompaction enqueues a manual, model, or mandatory L2 request.
// Concurrent requests are coalesced while preserving every schedule ID.
func (r *Reducer) ScheduleCompaction(trigger CompactionTrigger, focus, callID string) CompactionReceipt {
	id := fmt.Sprintf("sched-%d", len(r.pendingSchedules)+r.episodeCounter+1)
	rec := CompactionReceipt{
		ScheduleID: id,
		Trigger:    trigger,
		Focus:      strings.TrimSpace(focus),
		CallID:     callID,
		Status:     StatusScheduled,
	}
	r.pendingSchedules = append(r.pendingSchedules, rec)
	r.recordDiag(LevelL2, StatusScheduled, fmt.Sprintf("%s compaction scheduled", trigger))
	return rec
}

// PendingScheduleIDs returns the coalesced schedule IDs awaiting execution.
func (r *Reducer) PendingScheduleIDs() []string {
	ids := make([]string, len(r.pendingSchedules))
	for i, s := range r.pendingSchedules {
		ids[i] = s.ScheduleID
	}
	return ids
}

// RunL2 executes coalesced L2 compaction at a clean turn boundary. It enforces:
//   - Native compaction only when Capabilities.CanCompact is true on the adapter
//   - Anchored generic fallback stripping ContentReasoning & preserving verbatim user text
//   - Max 3 semantic generations total per episode and at most 1 optional verification
//   - Structural validation gates that optional verification can never override
//   - Escalation after 2 no-progress compact/retrieve cycles
func (r *Reducer) RunL2(ctx context.Context, focus string) (ReductionResult, error) {
	if err := ctx.Err(); err != nil {
		r.recordDiag(LevelL2, StatusCancelled, "cancelled before compaction")
		return ReductionResult{Level: LevelL2, Status: StatusCancelled, Reason: "cancelled"}, err
	}
	if r.projection.Frozen() {
		return ReductionResult{}, ErrProjectionFrozen
	}

	satisfied := r.PendingScheduleIDs()
	if focus == "" && len(r.pendingSchedules) > 0 {
		focus = r.pendingSchedules[len(r.pendingSchedules)-1].Focus
	}
	r.pendingSchedules = nil

	r.episodeCounter++
	epID := fmt.Sprintf("ep-%d", r.episodeCounter)

	if r.noProgressCycles >= MaxNoProgressCycles {
		reason := "two no-progress compact/retrieve cycles reached; escalating to L3"
		r.persistEpisode(epID, StatusNoBenefit, 0, reason)
		r.recordDiag(LevelL2, StatusNoBenefit, reason)
		return ReductionResult{
			Level:        LevelL2,
			Status:       StatusNoBenefit,
			EpisodeID:    epID,
			Reason:       reason,
			Warning:      reason,
			SatisfiedIDs: satisfied,
		}, nil
	}

	items := r.projection.Items()
	before, err := Measure(provider.CompletionRequest{Messages: r.projection.Messages(), Tools: r.tools})
	if err != nil {
		return ReductionResult{}, err
	}

	var sourceMsgs []provider.Message
	var sourceRefs []string
	var hardItems []Item
	for _, it := range items {
		if it.Protection == ProtectionHard {
			hardItems = append(hardItems, it)
			continue
		}
		sourceMsgs = append(sourceMsgs, stripPrivateReasoning(it.Message))
		if it.RecoveryRef != "" {
			sourceRefs = append(sourceRefs, it.RecoveryRef)
		} else {
			sourceRefs = append(sourceRefs, it.ID)
		}
	}
	if len(sourceMsgs) == 0 {
		r.noProgressCycles++
		reason := "no non-protected history available to compact"
		r.persistEpisode(epID, StatusNoBenefit, 0, reason)
		r.recordDiag(LevelL2, StatusNoBenefit, reason)
		return ReductionResult{
			Level:        LevelL2,
			Status:       StatusNoBenefit,
			BeforeBytes:  before,
			AfterBytes:   before,
			EpisodeID:    epID,
			Reason:       reason,
			SatisfiedIDs: satisfied,
		}, nil
	}

	maxOut := r.limits.MaxSummaryTokens
	if r.caps.Output > 0 && r.caps.Output < maxOut {
		maxOut = r.caps.Output
	}
	req := CompactionRequest{
		EpisodeID:       epID,
		Focus:           focus,
		MaxOutputTokens: maxOut,
		Messages:        sourceMsgs,
		SourceRefs:      sourceRefs,
	}

	attempts := 0
	verifications := 0
	var accepted *CompactionCandidate
	var lastErr string

	for attempts < MaxSemanticGenerations {
		if err := ctx.Err(); err != nil {
			r.persistEpisode(epID, StatusCancelled, attempts, "cancelled during compaction")
			r.recordDiag(LevelL2, StatusCancelled, "cancelled during compaction")
			return ReductionResult{Level: LevelL2, Status: StatusCancelled, EpisodeID: epID, SatisfiedIDs: satisfied}, err
		}
		attempts++

		var cand CompactionCandidate
		var genErr error
		if r.caps.CanCompact && r.nativeCompactor != nil {
			cand, genErr = r.nativeCompactor.Compact(ctx, req)
		} else if r.genericFallback != nil {
			cand, genErr = r.genericFallback(ctx, req)
		} else {
			lastErr = "no compatible compactor or generic fallback configured"
			break
		}
		if genErr != nil {
			lastErr = genErr.Error()
			continue
		}
		if err := validateCompactionCandidate(cand, req); err != nil {
			lastErr = err.Error()
			continue
		}
		if r.journal != nil {
			missingRef := false
			for _, ref := range cand.CoveredRefs {
				if strings.HasPrefix(ref, "art-") && !r.journal.HasArtifact(ref) {
					lastErr = fmt.Sprintf("compaction candidate cited missing artifact ref %q", ref)
					missingRef = true
					break
				}
			}
			if missingRef {
				continue
			}
		}
		if r.verifier != nil && verifications < MaxSemanticVerifications {
			verifications++
			if err := r.verifier.Verify(ctx, req, cand); err != nil {
				lastErr = "semantic verification rejected candidate: " + err.Error()
				continue
			}
		}
		accepted = &cand
		break
	}

	if accepted == nil {
		r.noProgressCycles++
		if lastErr == "" {
			lastErr = "compaction failed after max semantic generations"
		}
		r.persistEpisode(epID, StatusFailed, attempts, lastErr)
		r.recordDiag(LevelL2, StatusFailed, lastErr)
		return ReductionResult{
			Level:        LevelL2,
			Status:       StatusFailed,
			BeforeBytes:  before,
			AfterBytes:   before,
			EpisodeID:    epID,
			Reason:       lastErr,
			SatisfiedIDs: satisfied,
		}, nil
	}

	summaryID := "sum-" + epID
	summaryText := fmt.Sprintf("[Compacted summary %s; refs: %s]\n%s", epID, strings.Join(accepted.CoveredRefs, ", "), accepted.Summary)
	summaryItem := Item{
		ID:          summaryID,
		Origin:      protocol.OriginLocal,
		RecoveryRef: accepted.CoveredRefs[0],
		Version:     1,
		Protection:  ProtectionSoft,
		SourceSeq:   r.projection.SourceCursor(),
		Message: provider.Message{
			Role:    provider.RoleAssistant,
			Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: summaryText}},
		},
	}

	nextItems := make([]Item, 0, len(hardItems)+1)
	nextItems = append(nextItems, hardItems...)
	nextItems = append(nextItems, summaryItem)

	nextMsgs := make([]provider.Message, 0, len(nextItems))
	for _, it := range nextItems {
		nextMsgs = append(nextMsgs, it.Message)
	}
	after, err := Measure(provider.CompletionRequest{Messages: nextMsgs, Tools: r.tools})
	if err != nil {
		return ReductionResult{}, err
	}
	if after >= before {
		r.noProgressCycles++
		reason := "compaction produced no size benefit"
		r.persistEpisode(epID, StatusNoBenefit, attempts, reason)
		r.recordDiag(LevelL2, StatusNoBenefit, reason)
		return ReductionResult{
			Level:        LevelL2,
			Status:       StatusNoBenefit,
			BeforeBytes:  before,
			AfterBytes:   after,
			EpisodeID:    epID,
			Reason:       reason,
			SatisfiedIDs: satisfied,
		}, nil
	}

	newRev := r.projection.Revision() + 1
	if err := r.projection.Commit(ProjectionCommit{
		BaseRevision:    r.projection.Revision(),
		Revision:        newRev,
		SourceCursor:    r.projection.SourceCursor(),
		Items:           nextItems,
		SatisfiedScheds: satisfied,
		Reason:          "L2 compaction " + epID,
	}); err != nil {
		return ReductionResult{}, err
	}

	r.noProgressCycles = 0
	r.ineffectiveL3 = false
	r.persistEpisode(epID, StatusCompleted, attempts, "L2 compaction committed")
	r.recordDiag(LevelL2, StatusCompleted, "L2 compaction committed")
	return ReductionResult{
		Level:        LevelL2,
		Status:       StatusCompleted,
		BeforeBytes:  before,
		AfterBytes:   after,
		NewRevision:  newRev,
		EpisodeID:    epID,
		Reason:       "L2 compaction committed",
		SatisfiedIDs: satisfied,
	}, nil
}

// ReconstructL3 performs one deterministic portable reconstruction in strict
// priority order:
//  1. Mandatory policy, hard-protected original text, protocol obligations
//  2. Task status & unknown effects
//  3. Fresh authorized observations
//  4. Recent complete groups & failure evidence
//  5. Earlier summaries & durable recovery references
func (r *Reducer) ReconstructL3(taskStatus string, unknownEffects, freshObservations []string) (ReductionResult, error) {
	if r.projection.Frozen() {
		return ReductionResult{}, ErrProjectionFrozen
	}
	if r.ineffectiveL3 {
		r.recordDiag(LevelL3, StatusNoBenefit, "previous L3 reconstruction was ineffective; stop required")
		return ReductionResult{
			Level:  LevelL3,
			Status: StatusNoBenefit,
			Reason: "previous L3 reconstruction was ineffective; stop required",
		}, nil
	}

	items := r.projection.Items()
	before, err := Measure(provider.CompletionRequest{Messages: r.projection.Messages(), Tools: r.tools})
	if err != nil {
		return ReductionResult{}, err
	}

	var hard, failureEvidence, summaries []Item
	var refs []string
	for _, it := range items {
		switch {
		case it.Protection == ProtectionHard:
			hard = append(hard, it)
		case it.IsError:
			failureEvidence = append(failureEvidence, it)
		case strings.HasPrefix(it.ID, "sum-") || strings.HasPrefix(it.ID, "l3-state-"):
			summaries = append(summaries, it)
		default:
			if it.RecoveryRef != "" {
				refs = append(refs, it.RecoveryRef)
			}
		}
	}

	next := make([]Item, 0, len(hard)+len(failureEvidence)+len(summaries)+2)
	next = append(next, hard...)

	var sections []string
	if strings.TrimSpace(taskStatus) != "" {
		sections = append(sections, "Task status: "+strings.TrimSpace(taskStatus))
	}
	if len(unknownEffects) > 0 {
		sections = append(sections, "Unknown effects: "+strings.Join(unknownEffects, ", "))
	}
	if len(freshObservations) > 0 {
		sections = append(sections, "Fresh observations: "+strings.Join(freshObservations, "; "))
	}
	if len(refs) > 0 {
		sections = append(sections, "Recoverable refs: "+strings.Join(refs, ", "))
	}
	if len(sections) > 0 {
		next = append(next, Item{
			ID:         fmt.Sprintf("l3-state-rev-%d", r.projection.Revision()+1),
			Origin:     protocol.OriginLocal,
			Version:    1,
			Protection: ProtectionSoft,
			SourceSeq:  r.projection.SourceCursor(),
			Message: provider.Message{
				Role:    provider.RoleAssistant,
				Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: strings.Join(sections, "\n")}},
			},
		})
	}
	next = append(next, failureEvidence...)
	next = append(next, summaries...)

	nextMsgs := make([]provider.Message, 0, len(next))
	for _, it := range next {
		nextMsgs = append(nextMsgs, it.Message)
	}
	after, err := Measure(provider.CompletionRequest{Messages: nextMsgs, Tools: r.tools})
	if err != nil {
		return ReductionResult{}, err
	}
	if after >= before {
		r.ineffectiveL3 = true
		r.recordDiag(LevelL3, StatusNoBenefit, "L3 reconstruction did not reduce context size")
		return ReductionResult{
			Level:       LevelL3,
			Status:      StatusNoBenefit,
			BeforeBytes: before,
			AfterBytes:  after,
			Reason:      "L3 reconstruction did not reduce context size",
		}, nil
	}

	newRev := r.projection.Revision() + 1
	if err := r.projection.Commit(ProjectionCommit{
		BaseRevision: r.projection.Revision(),
		Revision:     newRev,
		SourceCursor: r.projection.SourceCursor(),
		Items:        next,
		Reason:       "L3 deterministic portable reconstruction",
	}); err != nil {
		return ReductionResult{}, err
	}
	r.recordDiag(LevelL3, StatusCompleted, "L3 reconstruction committed")
	return ReductionResult{
		Level:       LevelL3,
		Status:      StatusCompleted,
		BeforeBytes: before,
		AfterBytes:  after,
		NewRevision: newRev,
		Reason:      "L3 reconstruction committed",
	}, nil
}

// BuildRecoverableStop constructs the deterministic L4 stop payload with
// bounded optional handover (<= 1024 tokens). Context rollback never performs
// external undo.
func (r *Reducer) BuildRecoverableStop(taskStatus string, failedChecks, pendingInstructions []string, handover string) RecoverableStop {
	var unknown []string
	if r.journal != nil {
		unknown = r.journal.UncertainOperations()
	}
	var evidenceIDs []string
	for _, it := range r.projection.Items() {
		if it.RecoveryRef != "" {
			evidenceIDs = append(evidenceIDs, it.RecoveryRef)
		}
	}
	maxHandoverBytes := r.limits.MaxHandoverTokens * 4
	if len(handover) > maxHandoverBytes {
		handover = handover[:maxHandoverBytes]
	}
	r.recordDiag(LevelL4, StatusCompleted, "recoverable stop prepared")
	return RecoverableStop{
		TaskStatus:          taskStatus,
		UnknownEffects:      unknown,
		FailedChecks:        slices.Clone(failedChecks),
		EvidenceIDs:         evidenceIDs,
		PendingInstructions: slices.Clone(pendingInstructions),
		ResumeOptions: []string{
			"reconcile uncertain external effects before continuing",
			"start a focused follow-up task referencing the durable evidence IDs",
		},
		HandoverSummary: handover,
	}
}

// Diagnostics returns /context and /compact diagnostic telemetry.
func (r *Reducer) Diagnostics() (Diagnostics, error) {
	items := r.projection.Items()
	floor, err := MeasureFloor(items, r.tools)
	if err != nil {
		return Diagnostics{}, err
	}
	offloaded, superseded := 0, 0
	for _, it := range items {
		if it.Offloaded {
			offloaded++
		}
		if it.Superseded {
			superseded++
		}
	}
	return Diagnostics{
		LastStatus:       r.lastStatus,
		LastLevel:        r.lastLevel,
		LastReason:       r.lastReason,
		Floor:            floor,
		Headroom:         Headroom(r.budget.Hard),
		Reserve:          r.reserve,
		Budget:           r.budget,
		ActiveItems:      len(items),
		OffloadedItems:   offloaded,
		SupersededItems:  superseded,
		NoProgressCycles: r.noProgressCycles,
		Episodes:         r.episodeCounter,
	}, nil
}

// FormatContextDiagnostics renders a human-readable /context summary.
func (r *Reducer) FormatContextDiagnostics() (string, error) {
	d, err := r.Diagnostics()
	if err != nil {
		return "", err
	}
	status := string(d.LastStatus)
	if status == "" {
		status = "idle"
	}
	return fmt.Sprintf(
		"Reduction: %s (%s) — %s\nFloor: %d | Headroom: %d | Reserve: %d | Hard budget: %d\nItems: %d active (%d offloaded, %d superseded) | Episodes: %d | No-progress: %d",
		status, d.LastLevel, d.LastReason,
		d.Floor, d.Headroom, d.Reserve, d.Budget.Hard,
		d.ActiveItems, d.OffloadedItems, d.SupersededItems, d.Episodes, d.NoProgressCycles,
	), nil
}

func (r *Reducer) recordDiag(level ReductionLevel, status ReductionStatus, reason string) {
	r.lastLevel = level
	r.lastStatus = status
	r.lastReason = reason
}

func (r *Reducer) persistEpisode(epID string, status ReductionStatus, attempts int, reason string) {
	if r.journal == nil {
		return
	}
	var protected []string
	for _, it := range r.projection.Items() {
		if it.Protection == ProtectionHard {
			protected = append(protected, it.ID)
		}
	}
	_, _ = r.journal.RecordCompactionEpisode(journal.CompactionEpisodeInput{
		EpisodeID:        epID,
		Status:           string(status),
		Attempts:         attempts,
		NoProgressCycles: r.noProgressCycles,
		SourceCursor:     r.projection.SourceCursor(),
		ProtectedIDs:     protected,
		Reason:           reason,
	})
}

func validateCompactionCandidate(c CompactionCandidate, req CompactionRequest) error {
	if c.ProviderError != nil {
		return c.ProviderError
	}
	if c.Malformed || c.Truncated {
		return errors.New("compaction candidate malformed or truncated")
	}
	if strings.TrimSpace(c.Summary) == "" {
		return errors.New("empty compaction summary")
	}
	if c.OutputTokens > req.MaxOutputTokens && req.MaxOutputTokens > 0 {
		return errors.New("compaction summary exceeded output token limit")
	}
	if len(c.CoveredRefs) == 0 {
		return errors.New("compaction candidate missing explicit source coverage refs")
	}
	allowed := make(map[string]bool, len(req.SourceRefs))
	for _, ref := range req.SourceRefs {
		allowed[ref] = true
	}
	for _, ref := range c.CoveredRefs {
		if !allowed[ref] {
			return fmt.Errorf("compaction candidate cited unknown source ref %q", ref)
		}
	}
	return nil
}

func stripPrivateReasoning(m provider.Message) provider.Message {
	out := provider.Message{Role: m.Role}
	for _, b := range m.Content {
		if b.Kind == provider.ContentReasoning {
			continue
		}
		out.Content = append(out.Content, b)
	}
	return out
}

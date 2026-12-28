package contextengine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

const (
	MaxSummaryOutputTokens      = 4096
	MaxVerificationOutputTokens = 1024
	MaxHandoverOutputTokens     = 1024
	MaxSemanticGenerations      = 3
	MaxVerifications            = 1
	MaxTransientRetries         = 2
	DefaultOffloadThreshold     = 8 << 10
	DefaultOffloadPreviewBytes  = 1024
	MaxNoProgressCycles         = 2
)

type Protection string

const (
	ProtectionHard     Protection = "hard"
	ProtectionSoft     Protection = "soft"
	ProtectionOrdinary Protection = "ordinary"
)

type ItemKind string

const (
	ItemPolicy      ItemKind = "policy"
	ItemUserInput   ItemKind = "user_input"
	ItemAssistant   ItemKind = "assistant"
	ItemToolResult  ItemKind = "tool_result"
	ItemSummary     ItemKind = "summary"
	ItemStatus      ItemKind = "status"
	ItemObservation ItemKind = "observation"
	ItemHandover    ItemKind = "handover"
)

// ContextItem is one versioned, addressable element in the active projection.
type ContextItem struct {
	ID              string           `json:"id"`
	Origin          protocol.Origin  `json:"origin"`
	Scope           string           `json:"scope,omitempty"`
	RecoveryRef     string           `json:"recovery_ref,omitempty"`
	ArtifactID      string           `json:"artifact_id,omitempty"`
	ArtifactRefs    []string         `json:"artifact_refs,omitempty"`
	ArtifactBytes   int64            `json:"artifact_bytes,omitempty"`
	Version         uint64           `json:"version"`
	Protection      Protection       `json:"protection"`
	Kind            ItemKind         `json:"kind"`
	Message         provider.Message `json:"message"`
	ContentKey      string           `json:"content_key,omitempty"`
	ContentDigest   string           `json:"content_digest,omitempty"`
	SupersededBy    string           `json:"superseded_by,omitempty"`
	Offloaded       bool             `json:"offloaded,omitempty"`
	Reclaimed       bool             `json:"reclaimed,omitempty"`
	OriginalBytes   int64            `json:"original_bytes,omitempty"`
	Truncated       bool             `json:"truncated,omitempty"`
	FailureEvidence bool             `json:"failure_evidence,omitempty"`
	GroupID         string           `json:"group_id,omitempty"`
	SourceSeq       int64            `json:"source_seq,omitempty"`
	ToolName        string           `json:"tool_name,omitempty"`
	SideEffecting   bool             `json:"side_effecting,omitempty"`
}

// ProjectionSnapshot is the durable, reconstructible projection payload stored
// in a private artifact and referenced atomically by KindProjectionCommit.
type ProjectionSnapshot struct {
	HistoryCount         int           `json:"history_count,omitempty"`
	HistoryDigest        string        `json:"history_digest,omitempty"`
	FormatVersion        int           `json:"format_version"`
	BaseRevision         uint64        `json:"base_revision"`
	Revision             uint64        `json:"revision"`
	SourceCursor         int64         `json:"source_cursor"`
	Items                []ContextItem `json:"items"`
	ProtectedIDs         []string      `json:"protected_ids,omitempty"`
	PendingIDs           []string      `json:"pending_ids,omitempty"`
	AppliedDeliveryIDs   []string      `json:"applied_delivery_ids,omitempty"`
	SatisfiedScheduleIDs []string      `json:"satisfied_schedule_ids,omitempty"`
	PinnedArtifacts      []string      `json:"pinned_artifacts,omitempty"`
	NoProgressCycles     int           `json:"no_progress_cycles,omitempty"`
	L3Exhausted          bool          `json:"l3_exhausted,omitempty"`
	LastL1Revision       uint64        `json:"last_l1_revision,omitempty"`
	LastL1Ineffective    bool          `json:"last_l1_ineffective,omitempty"`
	ProviderModel        string        `json:"provider_model,omitempty"`
}

// ReductionDiagnostics reports current budget, floor, reserve and reduction state for /context.
type ReductionDiagnostics struct {
	Revision         uint64                   `json:"revision"`
	SourceCursor     int64                    `json:"source_cursor"`
	Tokens           int                      `json:"tokens"`
	Bytes            int                      `json:"bytes"`
	Floor            int                      `json:"floor"`
	Headroom         int                      `json:"headroom"`
	Budget           Budget                   `json:"budget"`
	ProtectedCount   int                      `json:"protected_count"`
	PinnedArtifacts  int                      `json:"pinned_artifacts"`
	Stats            journal.CompactionStats  `json:"stats"`
	LastLevel        string                   `json:"last_level,omitempty"`
	LastStatus       journal.CompactionStatus `json:"last_status,omitempty"`
	LastReason       string                   `json:"last_reason,omitempty"`
	NoProgressCycles int                      `json:"no_progress_cycles"`
	L3Exhausted      bool                     `json:"l3_exhausted"`
	FloorWarning     bool                     `json:"floor_warning"`
	Frozen           bool                     `json:"frozen"`
}

// Headroom returns H = ceil(5% * B) using overflow-safe integer arithmetic.
func Headroom(hard int) int {
	if hard <= 0 {
		return 0
	}
	return hard/20 + (hard%20*5+99)/100
}

func cloneContextItems(items []ContextItem) []ContextItem {
	if len(items) == 0 {
		return nil
	}
	out := make([]ContextItem, len(items))
	for i, item := range items {
		item.Message = protocol.CloneMessages([]provider.Message{item.Message})[0]
		item.ArtifactRefs = slices.Clone(item.ArtifactRefs)
		out[i] = item
	}
	return out
}

func contentDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func protectedIDs(items []ContextItem) []string {
	var ids []string
	for _, item := range items {
		if item.Protection == ProtectionHard {
			ids = append(ids, item.ID)
		}
	}
	return ids
}

func pinnedArtifactIDs(items []ContextItem) []string {
	seen := make(map[string]bool)
	var ids []string
	for _, item := range items {
		for _, id := range item.ArtifactRefs {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		if item.ArtifactID != "" && !seen[item.ArtifactID] {
			seen[item.ArtifactID] = true
			ids = append(ids, item.ArtifactID)
		}
	}
	sort.Strings(ids)
	return ids
}

// ProtectedIdentity returns a deterministic digest over all hard-protected
// user inputs so reduction and restart can verify zero silent protection loss.
func ProtectedIdentity(items []ContextItem) string {
	hash := sha256.New()
	for _, item := range items {
		if item.Protection != ProtectionHard || item.Kind != ItemUserInput {
			continue
		}
		fmt.Fprintf(hash, "%s\x00", item.ID)
		for _, b := range item.Message.Content {
			fmt.Fprintf(hash, "%s:%s\x00", b.Kind, b.Text)
		}
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// verifyHardProtection ensures every hard-protected user input in base exists
// verbatim in candidate without modification or omission.
func verifyHardProtection(base, candidate []ContextItem) error {
	want := make(map[string]string)
	for _, item := range base {
		if item.Protection == ProtectionHard && item.Kind == ItemUserInput {
			want[item.ID] = itemText(item.Message)
		}
	}
	found := make(map[string]bool, len(want))
	for _, item := range candidate {
		if expected, ok := want[item.ID]; ok {
			if item.Protection != ProtectionHard || item.Kind != ItemUserInput || itemText(item.Message) != expected {
				return fmt.Errorf("hard-protected user input %q was altered", item.ID)
			}
			found[item.ID] = true
		}
	}
	for id := range want {
		if !found[id] {
			return fmt.Errorf("hard-protected user input %q was dropped", id)
		}
	}
	return nil
}

func itemText(m provider.Message) string {
	var b strings.Builder
	for _, block := range m.Content {
		switch block.Kind {
		case provider.ContentText:
			b.WriteString(block.Text)
		case provider.ContentToolResult:
			b.WriteString(block.Result.Content)
		}
	}
	return b.String()
}

// buildMessages constructs the normalized provider message list from active
// projection items, ensuring system policy precedes all user/assistant/tool turns.
func buildMessages(items []ContextItem) []provider.Message {
	var sys []provider.Message
	var body []provider.Message
	for _, item := range items {
		msg := protocol.CloneMessages([]provider.Message{item.Message})[0]
		if msg.Role == provider.RoleSystem {
			sys = append(sys, msg)
		} else {
			body = append(body, msg)
		}
	}
	if len(sys) > 1 {
		var merged strings.Builder
		for i, m := range sys {
			if i > 0 {
				merged.WriteString("\n\n")
			}
			merged.WriteString(itemText(m))
		}
		sys = []provider.Message{{
			Role:    provider.RoleSystem,
			Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: merged.String()}},
		}}
	}
	return append(sys, body...)
}

// measureRequestEstimate computes the conservative input token/wire estimate
// for req using the same sizing contract as Engine.Prepare.
func measureRequestEstimate(req provider.CompletionRequest, backend provider.Provider) (bytes, tokens int, err error) {
	n, err := Measure(req)
	if err != nil {
		return 0, 0, err
	}
	if pp, ok := backend.(provider.PreparingProvider); ok {
		prepared, err := pp.Prepare(req)
		if err != nil {
			// Fall back to normalized bytes if the provider cannot prepare (e.g. too large).
			return n, n, nil
		}
		return n, prepared.WireBytes(), nil
	}
	return n, n, nil
}

// MeasureFloor directly measures the mandatory floor F: mandatory policy/instructions,
// all hard-protected original user texts, active protocol obligations, and tools.
func (e *Engine) MeasureFloor() (int, error) {
	var mandatory []ContextItem
	activeGroup := e.activeUnfinishedGroupID()
	for _, item := range e.items {
		if item.Protection == ProtectionHard || (activeGroup != "" && item.GroupID == activeGroup) {
			mandatory = append(mandatory, item)
		}
	}
	msgs := buildMessages(mandatory)
	if len(msgs) == 0 {
		return 0, nil
	}
	req := provider.CompletionRequest{
		Messages: msgs,
		Tools:    slices.Clone(e.request.Tools),
	}
	_, tokens, err := measureRequestEstimate(req, e.backend)
	return tokens, err
}

func (e *Engine) activeUnfinishedGroupID() string {
	if len(e.items) == 0 {
		return ""
	}
	// If the latest item belongs to a tool group that has not yet been followed
	// by a non-tool assistant message, that group is an active protocol obligation.
	last := e.items[len(e.items)-1]
	if last.Kind == ItemToolResult && last.GroupID != "" {
		return last.GroupID
	}
	if last.Kind == ItemAssistant && len(e.pending) > 0 && last.GroupID != "" {
		return last.GroupID
	}
	return ""
}

// Items returns a detached copy of the current active projection items.
func (e *Engine) Items() []ContextItem {
	return cloneContextItems(e.items)
}

// Diagnostics returns reduction and admission diagnostics for /context.
func (e *Engine) Diagnostics() ReductionDiagnostics {
	floor, _ := e.MeasureFloor()
	bytes, tokens, _ := measureRequestEstimate(e.request, e.backend)
	if e.snapshot.Tokens > 0 {
		tokens = e.snapshot.Tokens
	}
	if e.snapshot.Bytes > 0 {
		bytes = e.snapshot.Bytes
	}
	h := Headroom(e.budget.Hard)
	diag := ReductionDiagnostics{
		Revision:         e.projectionRev,
		SourceCursor:     e.sourceCursor,
		Tokens:           tokens,
		Bytes:            bytes,
		Floor:            floor,
		Headroom:         h,
		Budget:           e.budget,
		ProtectedCount:   len(protectedIDs(e.items)),
		PinnedArtifacts:  len(pinnedArtifactIDs(e.items)),
		Stats:            e.stats,
		LastLevel:        e.lastEpisodeLevel,
		LastStatus:       e.lastEpisodeStatus,
		LastReason:       e.lastEpisodeReason,
		NoProgressCycles: e.noProgressCycles,
		L3Exhausted:      e.l3Exhausted,
		FloorWarning:     floor >= e.budget.Critical && floor+h <= e.budget.Hard,
		Frozen:           e.frozen,
	}
	if e.agentJournal != nil && e.scope.Valid() {
		diag.Stats = e.agentJournal.CompactionStats(e.scope)
		if ep, ok := e.agentJournal.LastEpisode(e.scope); ok {
			diag.LastLevel = ep.Level
			diag.LastStatus = ep.Status
			diag.LastReason = ep.Reason
		}
	}
	return diag
}

// requestDigest hashes the exact serialized request so unchanged overflowing
// requests are never resent.
func requestDigest(req provider.CompletionRequest) string {
	data, err := json.Marshal(req)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

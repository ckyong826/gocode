package contextengine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

// SwitchReport summarizes a portable provider/model switch performed at a safe boundary.
type SwitchReport struct {
	FromProviderModel          string
	ToProviderModel            string
	PreservedOriginals         int
	StrippedOpaqueBlocks       int
	KeptCompatibleContinuation bool
	DestinationBudget          Budget
	DestinationTokens          int
	ReducedDuringSwitch        bool
	EpisodeNoProgressCycles    int
	EpisodeL3Exhausted         bool
}

// SwitchProviderModel migrates the active projection to targetProvider at a safe
// logical boundary. It preserves portable original user texts, evidence refs,
// generic summaries, durable episode counters, and root budget charges (never
// creating a new budget or resetting unresolved episodes). Opaque/native
// continuation data is kept ONLY for compatible adapters. On ANY failure, the
// previous valid engine state remains completely intact.
func (e *Engine) SwitchProviderModel(
	ctx context.Context,
	targetProvider provider.Provider,
	tokenCap int,
	freshInstructions string,
	targetTools []provider.ToolDefinition,
	continuation *protocol.ContinuationHandle,
) (*SwitchReport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if targetProvider == nil {
		return nil, errors.New("target provider is required")
	}
	if e.frozen {
		return nil, ErrProjectionFrozen
	}
	// Must switch only at a safe logical turn boundary (no in-flight response or open tool calls).
	if len(e.pending) != 0 || e.responsePending {
		return nil, errors.New("provider/model switch requires a safe boundary with no pending tool calls or active stream")
	}

	// Snapshot current valid state so any failure restores it cleanly!
	prevBackend := e.backend
	prevCaps := e.caps
	prevBudget := e.budget
	prevItems := cloneContextItems(e.items)
	prevReq := provider.CompletionRequest{
		Messages: protocol.CloneMessages(e.request.Messages),
		Tools:    slices.Clone(e.request.Tools),
	}
	prevCounted := e.countedMessages
	prevNormBytes := e.normalizedBytes
	prevCalib := e.calibrated
	prevCalibBase := e.calibrationBase
	prevRev := e.revision
	prevProjRev := e.projectionRev
	prevCursor := e.sourceCursor
	prevOverflow := e.lastOverflowDigest
	prevNoProgress := e.noProgressCycles
	prevL3Exhausted := e.l3Exhausted
	restore := func() {
		e.backend = prevBackend
		e.caps = prevCaps
		e.budget = prevBudget
		e.items = prevItems
		e.request = prevReq
		e.countedMessages = prevCounted
		e.normalizedBytes = prevNormBytes
		e.calibrated = prevCalib
		e.calibrationBase = prevCalibBase
		e.revision = prevRev
		e.projectionRev = prevProjRev
		e.sourceCursor = prevCursor
		e.lastOverflowDigest = prevOverflow
		e.noProgressCycles = prevNoProgress
		e.l3Exhausted = prevL3Exhausted
	}

	// Compute destination capabilities and budget limits.
	targetCaps := provider.Capabilities{}
	if pp, ok := targetProvider.(provider.CapabilityProvider); ok {
		targetCaps = pp.Capabilities()
	}
	effectiveCap := UnknownModelInputTokens
	if targetCaps.Window > 0 || targetCaps.Input > 0 {
		effectiveCap = max(targetCaps.Window, targetCaps.Input)
	}
	if tokenCap > 0 {
		effectiveCap = tokenCap
	}
	destBudget, err := NewBudget(targetCaps, effectiveCap, InputTokenMargin)
	if err != nil {
		return nil, fmt.Errorf("incompatible destination model budget: %w", err)
	}

	fromModel := e.providerModel()
	toModel := ""
	if targetCaps.Dialect != "" || targetCaps.Model != "" {
		toModel = targetCaps.Dialect + "/" + targetCaps.Model
	}

	// Check opaque continuation compatibility (only keep if adapter matches!).
	keptContinuation := false
	if continuation != nil {
		if err := continuation.Compatible(targetCaps.Dialect, targetCaps.Model, targetCaps.Dialect, e.turn); err == nil {
			keptContinuation = true
		} else if targetCaps.RequiresToolReasoning && len(e.pending) > 0 {
			return nil, fmt.Errorf("%w: %v", ErrUnsupportedMigration, err)
		}
	}

	// Build candidate portable items for destination provider.
	candidate := cloneContextItems(e.items)
	strippedOpaque := 0
	sameAdapter := fromModel != "" && fromModel == toModel

	for i := range candidate {
		// Strip provider-private reasoning when migrating across incompatible adapters.
		if !sameAdapter && candidate[i].Message.Role == provider.RoleAssistant {
			filtered := make([]provider.ContentBlock, 0, len(candidate[i].Message.Content))
			for _, b := range candidate[i].Message.Content {
				if b.Kind == provider.ContentReasoning {
					strippedOpaque++
					continue
				}
				filtered = append(filtered, b)
			}
			candidate[i].Message.Content = filtered
		}
	}

	// Refresh scoped instructions if provided.
	if freshInstructions != "" {
		replaced := false
		for i := range candidate {
			if candidate[i].Kind == ItemPolicy {
				candidate[i].Message = provider.Message{
					Role:    provider.RoleSystem,
					Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: freshInstructions}},
				}
				candidate[i].Version++
				replaced = true
				break
			}
		}
		if !replaced {
			candidate = append([]ContextItem{{
				ID:         "policy:root",
				Origin:     protocol.OriginLocal,
				Scope:      e.scopeString(),
				Version:    1,
				Protection: ProtectionHard,
				Kind:       ItemPolicy,
				Message:    provider.Message{Role: provider.RoleSystem, Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: freshInstructions}}},
			}}, candidate...)
		}
	}

	// Validate verbatim hard protection and protocol logical turns!
	if err := verifyHardProtection(e.items, candidate); err != nil {
		return nil, fmt.Errorf("migration failed protection check: %w", err)
	}
	candidateMsgs := buildMessages(candidate)
	if err := protocol.ValidateRequestMessages(candidateMsgs); err != nil {
		return nil, fmt.Errorf("migration failed logical turn validation: %w", err)
	}

	// Check destination tool-reasoning compatibility on active unfinished turn.
	if targetCaps.RequiresToolReasoning {
		lastUser := -1
		for i, m := range candidateMsgs {
			if m.Role == provider.RoleUser {
				lastUser = i
			}
		}
		for i := lastUser + 1; i < len(candidateMsgs); i++ {
			if candidateMsgs[i].Role != provider.RoleAssistant {
				continue
			}
			hasCalls, hasReason := false, false
			for _, b := range candidateMsgs[i].Content {
				if b.Kind == provider.ContentToolCall {
					hasCalls = true
				}
				if b.Kind == provider.ContentReasoning && b.Text != "" {
					hasReason = true
				}
			}
			if hasCalls && !hasReason {
				return nil, fmt.Errorf("%w: destination model requires reasoning for active tool-call turn", ErrUnsupportedMigration)
			}
		}
	}

	destTools := slices.Clone(e.request.Tools)
	if targetTools != nil {
		destTools = slices.Clone(targetTools)
	}

	// Tentatively install destination provider/budget so we can measure & reduce if needed.
	// Note: e.noProgressCycles, e.l3Exhausted, e.stats, and e.budgetJournal are PRESERVED!
	e.backend = targetProvider
	e.caps = targetCaps
	e.budget = destBudget
	e.items = candidate
	e.request = provider.CompletionRequest{Messages: candidateMsgs, Tools: destTools}
	e.countedMessages = 0
	e.normalizedBytes = 0
	e.calibrated = 0
	e.calibrationBase = nil
	e.lastOverflowDigest = ""

	_, destTokens, err := measureRequestEstimate(e.request, targetProvider)
	if err != nil {
		restore()
		return nil, fmt.Errorf("destination measurement failed: %w", err)
	}
	headroom := Headroom(destBudget.Hard)
	// Fail fast before mutating durable journal state if mandatory floor itself cannot fit.
	if floor, fErr := e.MeasureFloor(); fErr == nil && floor+headroom > destBudget.Hard {
		restore()
		return nil, fmt.Errorf("%w: mandatory floor (%d + %d headroom) exceeds destination hard budget (%d)",
			ErrUnsupportedMigration, floor, headroom, destBudget.Hard)
	}
	reduced := false
	if destTokens+headroom > destBudget.Hard {
		// Try L1 then L3 deterministic reconstruction to fit smaller destination window.
		if reclaimed, _, after, rErr := e.ReclaimL1(); rErr == nil && reclaimed {
			destTokens = after
			reduced = true
		}
		if destTokens+headroom > destBudget.Hard && e.agentJournal != nil {
			out, l3Err := e.ReconstructL3(ctx, "portable provider switch reconstruction", nil)
			if l3Err != nil {
				restore()
				return nil, fmt.Errorf("destination reconstruction failed: %w", l3Err)
			}
			if out.Status == journal.CompactionCompleted && out.AfterTokens+headroom <= destBudget.Hard {
				destTokens = out.AfterTokens
				reduced = true
			}
		}
		if destTokens+headroom > destBudget.Hard {
			restore()
			return nil, fmt.Errorf("%w: active context (%d + %d headroom) exceeds destination hard budget (%d)",
				ErrUnsupportedMigration, destTokens, headroom, destBudget.Hard)
		}
	}

	// Verify destination adapter accepts the final frozen request if PreparingProvider.
	if pp, ok := targetProvider.(provider.PreparingProvider); ok {
		if _, err := pp.Prepare(e.request); err != nil {
			restore()
			return nil, fmt.Errorf("destination provider rejected migrated request: %w", err)
		}
	}

	e.revision++
	preservedOriginals := 0
	for _, it := range e.items {
		if it.Kind == ItemUserInput && it.Protection == ProtectionHard {
			preservedOriginals++
		}
	}
	return &SwitchReport{
		FromProviderModel:          fromModel,
		ToProviderModel:            toModel,
		PreservedOriginals:         preservedOriginals,
		StrippedOpaqueBlocks:       strippedOpaque,
		KeptCompatibleContinuation: keptContinuation,
		DestinationBudget:          destBudget,
		DestinationTokens:          destTokens,
		ReducedDuringSwitch:        reduced,
		EpisodeNoProgressCycles:    e.noProgressCycles,
		EpisodeL3Exhausted:         e.l3Exhausted,
	}, nil
}

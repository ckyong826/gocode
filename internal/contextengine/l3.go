package contextengine

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

// ReconstructL3 performs one deterministic portable reconstruction without any
// model call, shell execution, or historical tool execution.
// Priority order (exact):
//  1. Mandatory policy/instructions + hard-protected verbatim user text + protocol/schema obligations
//  2. Task status / unknowns
//  3. Fresh authorized observations (latest non-superseded reads already in projection)
//  4. Recent complete groups / failure evidence
//  5. Earlier summaries / recovery refs
func (e *Engine) ReconstructL3(ctx context.Context, reason string, scheduleIDs []string) (CompactionOutcome, error) {
	if e.frozen {
		return CompactionOutcome{}, ErrProjectionFrozen
	}
	if err := ctx.Err(); err != nil {
		return CompactionOutcome{Level: "L3", Status: journal.CompactionCancelled, Reason: "cancelled"}, err
	}

	episodeID := "l3-" + rand.Text()
	protectedID := ProtectedIdentity(e.items)
	sourceCursor := e.reductionCursor()
	_, beforeTokens, err := measureRequestEstimate(e.request, e.backend)
	if err != nil {
		return CompactionOutcome{}, err
	}
	headroom := Headroom(e.budget.Hard)
	targetLimit := e.budget.Hard - headroom

	// Tier 1: Mandatory policy + ALL hard-protected user text verbatim + active unfinished protocol group.
	activeGroup := e.activeUnfinishedGroupID()
	var tier1Policy, tier1Users, tier1Active []ContextItem
	for _, item := range e.items {
		switch {
		case item.Kind == ItemPolicy:
			tier1Policy = append(tier1Policy, item)
		case item.Protection == ProtectionHard && item.Kind == ItemUserInput:
			tier1Users = append(tier1Users, item)
		case activeGroup != "" && item.GroupID == activeGroup:
			tier1Active = append(tier1Active, item)
		}
	}

	// Tier 2: Deterministic task status & unknowns.
	var statusLines []string
	statusLines = append(statusLines, fmt.Sprintf("Projection revision: %d, source cursor: %d", e.projectionRev, sourceCursor))
	if e.agentJournal != nil {
		if ops := e.agentJournal.UncertainOperations(); len(ops) > 0 {
			statusLines = append(statusLines, "Uncertain operations requiring review: "+strings.Join(ops, ", "))
		}
	}
	if e.noProgressCycles >= MaxNoProgressCycles {
		statusLines = append(statusLines, fmt.Sprintf("Warning: %d no-progress reduction cycles; excerpts bounded.", e.noProgressCycles))
	}
	tier2Status := ContextItem{
		ID:         "l3-status-" + episodeID,
		Origin:     protocol.OriginLocal,
		Scope:      e.scopeString(),
		Version:    1,
		Protection: ProtectionSoft,
		Kind:       ItemStatus,
		Message:    provider.UserMessage("[L3 Task Status]\n" + strings.Join(statusLines, "\n")),
		SourceSeq:  sourceCursor,
	}

	// Tier 3: Fresh authorized observations (latest non-superseded read observations, no execution).
	maxExcerpt := 512
	if e.noProgressCycles >= MaxNoProgressCycles {
		maxExcerpt = 160
	}
	var obsLines []string
	artifacts := pinnedArtifactIDs(e.items)
	seenKey := make(map[string]bool)
	for i := len(e.items) - 1; i >= 0; i-- {
		item := e.items[i]
		if item.Kind == ItemObservation && !item.FailureEvidence {
			obsLines = append(obsLines, boundedPreview(itemText(item.Message), maxExcerpt))
		}
		if item.ContentKey != "" && item.SupersededBy == "" && !seenKey[item.ContentKey] {
			seenKey[item.ContentKey] = true
			excerpt := boundedPreview(itemText(item.Message), maxExcerpt)
			obsLines = append(obsLines, fmt.Sprintf("- %s (ref=%s): %s", item.ContentKey, nonEmpty(item.RecoveryRef, item.ID), excerpt))
		}
	}
	slices.Reverse(obsLines) // Deterministic chronological order.
	var tier3Obs *ContextItem
	if len(obsLines) > 0 {
		item := ContextItem{
			ID:           "l3-obs-" + episodeID,
			ArtifactRefs: artifacts,
			Origin:       protocol.OriginLocal,
			Scope:        e.scopeString(),
			Version:      1,
			Protection:   ProtectionSoft,
			Kind:         ItemObservation,
			Message:      provider.UserMessage("[L3 Fresh Authorized Observations]\n" + strings.Join(obsLines, "\n")),
			SourceSeq:    sourceCursor,
		}
		tier3Obs = &item
	}

	// Tier 4: Recent complete groups / failure evidence (condensed deterministically as text notes if needed).
	var failLines []string
	for _, item := range e.items {
		if item.FailureEvidence {
			excerpt := boundedPreview(itemText(item.Message), maxExcerpt)
			failLines = append(failLines, fmt.Sprintf("- failure %s (ref=%s): %s", item.ID, nonEmpty(item.RecoveryRef, item.ID), excerpt))
		}
	}
	var tier4Evidence *ContextItem
	if len(failLines) > 0 {
		item := ContextItem{
			ID:              "l3-evidence-" + episodeID,
			FailureEvidence: true,
			ArtifactRefs:    artifacts,
			Origin:          protocol.OriginLocal,
			Scope:           e.scopeString(),
			Version:         1,
			Protection:      ProtectionSoft,
			Kind:            ItemObservation,
			Message:         provider.UserMessage("[L3 Failure Evidence]\n" + strings.Join(failLines, "\n")),
			SourceSeq:       sourceCursor,
		}
		tier4Evidence = &item
	}

	// Tier 5: Earlier summaries & recovery refs.
	var summaryLines []string
	var refs []string
	refSeen := make(map[string]bool)
	for _, item := range e.items {
		if item.Kind == ItemSummary {
			summaryLines = append(summaryLines, boundedPreview(itemText(item.Message), maxExcerpt))
		}
		ref := item.RecoveryRef
		if item.ArtifactID != "" {
			ref = item.ArtifactID
		} else if ref != "" && e.agentJournal != nil {
			if _, ok := e.agentJournal.Lookup(e.scope, ref); !ok {
				continue
			}
		}
		if ref != "" && !refSeen[ref] {
			refSeen[ref] = true
			refs = append(refs, ref)
		}
	}
	for _, id := range artifacts {
		if !refSeen[id] {
			refs = append(refs, id)
		}
	}
	var tier5Earlier *ContextItem
	if len(summaryLines) > 0 || len(refs) > 0 {
		var body strings.Builder
		body.WriteString("[L3 Earlier Summaries and Recovery Refs]\n")
		for _, s := range summaryLines {
			body.WriteString(s)
			body.WriteByte('\n')
		}
		if len(refs) > 0 {
			body.WriteString("Refs: ")
			body.WriteString(strings.Join(refs, ", "))
		}
		item := ContextItem{
			ID:           "l3-refs-" + episodeID,
			ArtifactRefs: artifacts,
			Origin:       protocol.OriginLocal,
			Scope:        e.scopeString(),
			Version:      1,
			Protection:   ProtectionOrdinary,
			Kind:         ItemSummary,
			Message:      provider.UserMessage(body.String()),
			SourceSeq:    sourceCursor,
		}
		tier5Earlier = &item
	}

	// Assemble tiers deterministically in strict priority order: 1, 2, 3, 4, 5.
	// Drop lowest-priority optional tiers if needed to stay <= B - H.
	optionalTiers := []*ContextItem{&tier2Status, tier3Obs, tier4Evidence, tier5Earlier}
	var bestCandidate []ContextItem
	bestTokens := 0
	for keep := len(optionalTiers); keep >= 0; keep-- {
		cand := make([]ContextItem, 0, len(tier1Policy)+keep+len(tier1Users)+len(tier1Active))
		cand = append(cand, tier1Policy...)
		// Place hard-protected user text first among user messages, then L3 synthesized
		// notes (all RoleUser), then active unfinished protocol group at the end so
		// protocol.ValidateRequestMessages stays strictly valid.
		cand = append(cand, tier1Users...)
		for i := 0; i < keep; i++ {
			if optionalTiers[i] != nil {
				cand = append(cand, *optionalTiers[i])
			}
		}
		cand = append(cand, tier1Active...)
		msgs := buildMessages(cand)
		if protocol.ValidateRequestMessages(msgs) != nil {
			continue
		}
		_, tok, mErr := measureRequestEstimate(provider.CompletionRequest{
			Messages: msgs,
			Tools:    e.request.Tools,
		}, e.backend)
		if mErr != nil {
			continue
		}
		if tok <= targetLimit {
			bestCandidate = cand
			bestTokens = tok
			break
		}
	}

	outcome := CompactionOutcome{
		EpisodeID:    episodeID,
		ScheduleIDs:  scheduleIDs,
		Level:        "L3",
		BeforeTokens: beforeTokens,
		AfterTokens:  beforeTokens,
	}

	if bestCandidate == nil || (bestTokens >= beforeTokens && beforeTokens <= targetLimit) {
		e.l3Exhausted = true
		e.noProgressCycles++
		outcome.Status = journal.CompactionNoBenefit
		outcome.Reason = "deterministic L3 reconstruction could not fit within budget and headroom"
		ep := journal.CompactionEpisode{
			EpisodeID:         episodeID,
			ScheduleIDs:       scheduleIDs,
			Level:             "L3",
			Status:            outcome.Status,
			Reason:            outcome.Reason,
			SourceCursor:      sourceCursor,
			BaseRevision:      e.projectionRev,
			ProtectedIdentity: protectedID,
			NoProgressCycles:  e.noProgressCycles,
			L3Exhausted:       true,
			ProviderModel:     e.providerModel(),
		}
		if pErr := e.persistEpisode(ep); pErr != nil {
			return outcome, pErr
		}
		return outcome, nil
	}

	outcome.AfterTokens = bestTokens
	outcome.Status = journal.CompactionCompleted
	outcome.Reason = nonEmpty(reason, fmt.Sprintf("deterministic L3 reconstruction (%d -> %d tokens)", beforeTokens, bestTokens))
	ep := journal.CompactionEpisode{
		EpisodeID:         episodeID,
		ScheduleIDs:       scheduleIDs,
		Level:             "L3",
		Status:            journal.CompactionCompleted,
		Reason:            outcome.Reason,
		SourceCursor:      sourceCursor,
		BaseRevision:      e.projectionRev,
		ProtectedIdentity: protectedID,
		NoProgressCycles:  e.noProgressCycles,
		L3Exhausted:       false,
		ProviderModel:     e.providerModel(),
	}
	if err := e.activateProjection(bestCandidate, sourceCursor, scheduleIDs, "L3", journal.CompactionCompleted, outcome.Reason, &ep); err != nil {
		return outcome, err
	}
	outcome.NewRevision = e.projectionRev
	return outcome, nil
}

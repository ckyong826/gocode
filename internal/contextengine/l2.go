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

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

// CompactToolName is the reserved tool name for model-triggered exclusive compaction.
const CompactToolName = "compact"

type CompactionRequest struct {
	Origin         journal.CompactionOrigin
	Focus          string
	ToolCallID     string
	VerifySemantic bool
}

type CompactionOutcome struct {
	EpisodeID           string
	ScheduleIDs         []string
	Level               string
	Status              journal.CompactionStatus
	Reason              string
	BeforeTokens        int
	AfterTokens         int
	NewRevision         uint64
	SemanticGenerations int
	Verifications       int
	Retries             int
}

// ValidateModelToolBatch enforces exclusive model compaction calls.
// A mixed batch containing compact alongside any other tool call is rejected
// with one correlated error ToolResult per call.
func ValidateModelToolBatch(calls []provider.ToolCall) (isCompact bool, compactCall provider.ToolCall, rejected []provider.ToolResult) {
	compactIdx := -1
	for i, c := range calls {
		if c.Name == CompactToolName {
			compactIdx = i
			break
		}
	}
	if compactIdx < 0 {
		return false, provider.ToolCall{}, nil
	}
	if len(calls) == 1 {
		return true, calls[0], nil
	}
	rejected = make([]provider.ToolResult, len(calls))
	for i, c := range calls {
		rejected[i] = provider.ToolResult{
			CallID:  c.ID,
			Content: "mixed compaction and tool batch rejected: compact must be called exclusively without other tools",
			IsError: true,
		}
	}
	return false, provider.ToolCall{}, rejected
}

// ScheduleCompaction acquires the exclusive scheduler lock, coalesces any
// already-pending schedules preserving all IDs, and persists a durable receipt.
func (e *Engine) ScheduleCompaction(req CompactionRequest) (scheduleID string, coalesced []string, err error) {
	e.compactionMu.Lock()
	defer e.compactionMu.Unlock()
	if e.agentJournal == nil || !e.scope.Valid() {
		return "", nil, errors.New("compaction requires a scoped durable journal")
	}
	if e.frozen {
		return "", nil, ErrProjectionFrozen
	}
	if req.Origin == "" {
		req.Origin = journal.CompactionManual
	}
	if req.Origin == journal.CompactionModel && strings.TrimSpace(req.ToolCallID) == "" {
		return "", nil, errors.New("model compaction schedule requires a tool call ID")
	}
	scheduleID = "sched-" + rand.Text()
	for _, existing := range e.pendingSchedules {
		coalesced = append(coalesced, existing.ScheduleID)
	}
	focus := strings.TrimSpace(req.Focus)
	if len(focus) > 4096 {
		focus = trimUTF8Prefix(focus, 4096)
	}
	sched := journal.CompactionSchedule{
		ScheduleID:   scheduleID,
		Origin:       req.Origin,
		Focus:        focus,
		ToolCallID:   req.ToolCallID,
		CoalescedIDs: slices.Clone(coalesced),
	}
	if e.agentJournal != nil && e.scope.Valid() {
		if err := e.agentJournal.Append(journal.Record{
			FormatVersion:      2,
			RecordID:           "schedule-" + scheduleID,
			SessionID:          e.scope.SessionID,
			TaskID:             e.scope.TaskID,
			AgentID:            e.scope.AgentID,
			Kind:               journal.KindCompactionSchedule,
			CompactionSchedule: &sched,
		}); err != nil {
			if e.agentJournal.IsBlocked() {
				e.frozen = true
				return "", nil, errors.Join(ErrProjectionFrozen, err)
			}
			return "", nil, err
		}
	}
	e.pendingSchedules = append(e.pendingSchedules, sched)
	e.stats.Scheduled++
	return scheduleID, coalesced, nil
}

func (e *Engine) PendingSchedules() []journal.CompactionSchedule {
	e.compactionMu.Lock()
	defer e.compactionMu.Unlock()
	return slices.Clone(e.pendingSchedules)
}

func (e *Engine) clearSatisfiedPendingSchedules(ids []string) {
	if len(ids) == 0 {
		return
	}
	done := make(map[string]bool, len(ids))
	for _, id := range ids {
		done[id] = true
	}
	remaining := e.pendingSchedules[:0]
	for _, s := range e.pendingSchedules {
		if !done[s.ScheduleID] {
			remaining = append(remaining, s)
		}
	}
	e.pendingSchedules = remaining
}

// Compact runs one exclusive L2 compaction episode (native when compatible,
// otherwise anchored iterative generic fallback), validates all structural gates
// and optional semantic verification, and commits atomically or persists one
// durable terminal disposition.
func (e *Engine) Compact(ctx context.Context, req CompactionRequest) (CompactionOutcome, error) {
	if e.frozen {
		return CompactionOutcome{}, ErrProjectionFrozen
	}
	// Ensure at least one durable schedule receipt exists and coalesce pending schedules.
	e.compactionMu.Lock()
	hasPending := len(e.pendingSchedules) > 0
	e.compactionMu.Unlock()
	if !hasPending {
		if _, _, err := e.ScheduleCompaction(req); err != nil {
			return CompactionOutcome{}, err
		}
	}
	e.compactionMu.Lock()
	defer e.compactionMu.Unlock()

	schedules := slices.Clone(e.pendingSchedules)
	scheduleIDs := make([]string, 0, len(schedules))
	focus := strings.TrimSpace(req.Focus)
	for _, s := range schedules {
		scheduleIDs = append(scheduleIDs, s.ScheduleID)
		if focus == "" && s.Focus != "" {
			focus = s.Focus
		}
	}
	episodeID := "ep-" + rand.Text()
	protectedID := ProtectedIdentity(e.items)
	sourceCursor := e.reductionCursor()
	_, beforeTokens, err := measureRequestEstimate(e.request, e.backend)
	if err != nil {
		return CompactionOutcome{}, err
	}

	outcome := CompactionOutcome{
		EpisodeID:    episodeID,
		ScheduleIDs:  scheduleIDs,
		BeforeTokens: beforeTokens,
		AfterTokens:  beforeTokens,
	}

	finishTerminal := func(level string, status journal.CompactionStatus, reason string, retErr error) (CompactionOutcome, error) {
		outcome.Level = level
		outcome.Status = status
		outcome.Reason = reason
		if status == journal.CompactionNoBenefit || status == journal.CompactionFailed {
			e.noProgressCycles++
		}
		ep := journal.CompactionEpisode{
			EpisodeID:           episodeID,
			ScheduleIDs:         scheduleIDs,
			Level:               level,
			Status:              status,
			Reason:              reason,
			SourceCursor:        sourceCursor,
			BaseRevision:        e.projectionRev,
			ProtectedIdentity:   protectedID,
			SemanticGenerations: outcome.SemanticGenerations,
			Verifications:       outcome.Verifications,
			Retries:             outcome.Retries,
			NoProgressCycles:    e.noProgressCycles,
			L3Exhausted:         e.l3Exhausted,
			ProviderModel:       e.providerModel(),
		}
		if pErr := e.persistEpisode(ep); pErr != nil {
			return outcome, errors.Join(retErr, pErr)
		}
		return outcome, retErr
	}

	if err := ctx.Err(); err != nil {
		return finishTerminal("L2", journal.CompactionCancelled, "cancelled before compaction", err)
	}

	// Partition projection items into mandatory policy, hard-protected user texts,
	// compactable chronological protocol groups, and active unfinished tail.
	policy, hardUsers, groups, activeTail := partitionForCompaction(e.items, e.activeUnfinishedGroupID())
	if len(groups) == 0 {
		return finishTerminal("L2", journal.CompactionNoBenefit, "no compactable history groups", nil)
	}

	// Collect authorized recovery refs from compactable groups.
	var refs []string
	refSeen := make(map[string]bool)
	var artifacts []string
	for _, g := range groups {
		artifacts = append(artifacts, pinnedArtifactIDs(g)...)
		for _, item := range g {
			r := item.RecoveryRef
			if item.ArtifactID != "" {
				r = item.ArtifactID
			} else if r != "" && e.agentJournal != nil {
				if _, ok := e.agentJournal.Lookup(e.scope, r); !ok {
					continue
				}
			}
			if r != "" && !refSeen[r] {
				refSeen[r] = true
				refs = append(refs, r)
			}
		}
	}
	slices.Sort(artifacts)
	artifacts = slices.Compact(artifacts)
	for _, id := range artifacts {
		if !refSeen[id] {
			refs = append(refs, id)
		}
	}

	maxSummaryOut := clampOutputTokens(MaxSummaryOutputTokens, e.caps)
	var summaryText string
	var level string

	if nc, ok := e.backend.(provider.NativeCompactor); ok && e.caps.CanCompact {
		level = "L2_native"
		summaryText, err = e.runNativeCompaction(ctx, nc, groups, focus, maxSummaryOut, &outcome)
	} else {
		level = "L2_generic"
		summaryText, err = e.runGenericCompaction(ctx, groups, refs, focus, maxSummaryOut, &outcome)
	}
	if err != nil {
		if ctx.Err() != nil {
			return finishTerminal(level, journal.CompactionCancelled, "compaction cancelled", ctx.Err())
		}
		return finishTerminal(level, journal.CompactionFailed, err.Error(), nil)
	}

	// Build candidate projection preserving ALL policy + ALL hard-protected user texts verbatim!
	summaryBody := formatSummaryBlock(summaryText, len(groups), refs, focus)
	summaryItem := ContextItem{
		ID:           fmt.Sprintf("summary-%s", episodeID),
		Origin:       protocol.OriginLocal,
		Scope:        e.scopeString(),
		RecoveryRef:  "episode-" + episodeID,
		ArtifactRefs: artifacts,
		Version:      1,
		Protection:   ProtectionSoft,
		Kind:         ItemSummary,
		Message:      provider.UserMessage(summaryBody),
		SourceSeq:    sourceCursor,
	}

	candidate := make([]ContextItem, 0, len(policy)+len(hardUsers)+1+len(activeTail))
	candidate = append(candidate, policy...)
	candidate = append(candidate, summaryItem)
	candidate = append(candidate, hardUsers...)
	candidate = append(candidate, activeTail...)

	// Structural Gates BEFORE optional semantic verification!
	// Optional verification can NEVER override failed structural gates.
	if err := verifyHardProtection(e.items, candidate); err != nil {
		return finishTerminal(level, journal.CompactionFailed, "structural gate failed: "+err.Error(), nil)
	}
	candidateMsgs := buildMessages(candidate)
	if err := protocol.ValidateRequestMessages(candidateMsgs); err != nil {
		return finishTerminal(level, journal.CompactionFailed, "structural gate failed: "+err.Error(), nil)
	}
	if err := e.verifyRecoveryRefs(candidate); err != nil {
		return finishTerminal(level, journal.CompactionFailed, "structural gate failed: "+err.Error(), nil)
	}
	_, afterTokens, err := measureRequestEstimate(provider.CompletionRequest{
		Messages: candidateMsgs,
		Tools:    e.request.Tools,
	}, e.backend)
	if err != nil {
		return finishTerminal(level, journal.CompactionFailed, "measure candidate failed: "+err.Error(), nil)
	}
	outcome.AfterTokens = afterTokens
	headroom := Headroom(e.budget.Hard)
	if afterTokens+headroom > e.budget.Hard {
		return finishTerminal(level, journal.CompactionNoBenefit, fmt.Sprintf("compacted candidate exceeds budget+headroom (%d+%d > %d)", afterTokens, headroom, e.budget.Hard), nil)
	}
	if afterTokens >= beforeTokens {
		return finishTerminal(level, journal.CompactionNoBenefit, fmt.Sprintf("compaction did not reduce tokens (%d -> %d)", beforeTokens, afterTokens), nil)
	}

	// Optional semantic verification (<= 1024 output tokens, max 1 per episode).
	// Can reject a bad candidate; cannot override structural gates.
	if (req.VerifySemantic || e.verifyCompaction) && outcome.Verifications < MaxVerifications {
		okVerify, vErr := e.runSemanticVerification(ctx, summaryText, hardUsers, &outcome)
		if vErr != nil {
			if ctx.Err() != nil {
				return finishTerminal(level, journal.CompactionCancelled, "verification cancelled", ctx.Err())
			}
			return finishTerminal(level, journal.CompactionFailed, "verification failed: "+vErr.Error(), nil)
		}
		if !okVerify {
			return finishTerminal(level, journal.CompactionFailed, "semantic verification rejected summary", nil)
		}
	}

	// Commit atomically (durable artifact + KindProjectionCommit + KindCompactionEpisode).
	e.noProgressCycles = 0
	ep := journal.CompactionEpisode{
		EpisodeID:           episodeID,
		ScheduleIDs:         scheduleIDs,
		Level:               level,
		Status:              journal.CompactionCompleted,
		Reason:              fmt.Sprintf("reduced %d -> %d tokens", beforeTokens, afterTokens),
		SourceCursor:        sourceCursor,
		BaseRevision:        e.projectionRev,
		ProtectedIdentity:   protectedID,
		SemanticGenerations: outcome.SemanticGenerations,
		Verifications:       outcome.Verifications,
		Retries:             outcome.Retries,
		NoProgressCycles:    0,
		L3Exhausted:         e.l3Exhausted,
		ProviderModel:       e.providerModel(),
	}
	if err := e.activateProjection(candidate, sourceCursor, scheduleIDs, level, journal.CompactionCompleted, ep.Reason, &ep); err != nil {
		return outcome, err
	}
	outcome.Level = level
	outcome.Status = journal.CompactionCompleted
	outcome.Reason = ep.Reason
	outcome.NewRevision = e.projectionRev
	return outcome, nil
}

// partitionForCompaction splits items into policy, verbatim hard user inputs,
// complete chronological compactable groups, and the active unfinished tail.
func partitionForCompaction(items []ContextItem, activeGroup string) (policy, hardUsers []ContextItem, groups [][]ContextItem, activeTail []ContextItem) {
	var currentGroup []ContextItem
	var currentGroupID string
	flushGroup := func() {
		if len(currentGroup) > 0 {
			groups = append(groups, currentGroup)
			currentGroup = nil
			currentGroupID = ""
		}
	}
	for _, item := range items {
		switch {
		case item.Kind == ItemPolicy:
			policy = append(policy, item)
		case item.Protection == ProtectionHard && item.Kind == ItemUserInput:
			flushGroup()
			hardUsers = append(hardUsers, item)
		case activeGroup != "" && item.GroupID == activeGroup:
			flushGroup()
			activeTail = append(activeTail, item)
		default:
			if item.GroupID != "" {
				if currentGroupID != "" && currentGroupID != item.GroupID {
					flushGroup()
				}
				currentGroupID = item.GroupID
				currentGroup = append(currentGroup, item)
			} else {
				flushGroup()
				groups = append(groups, []ContextItem{item})
			}
		}
	}
	flushGroup()
	return policy, hardUsers, groups, activeTail
}

func (e *Engine) runNativeCompaction(ctx context.Context, nc provider.NativeCompactor, groups [][]ContextItem, focus string, maxOut int, out *CompactionOutcome) (string, error) {
	var msgs []provider.Message
	for _, g := range groups {
		for _, item := range g {
			msgs = append(msgs, stripReasoning(item.Message))
		}
	}
	for attempt := 0; ; attempt++ {
		if out.SemanticGenerations >= MaxSemanticGenerations {
			return "", errors.New("semantic generation cap reached")
		}
		category := journal.BudgetNative
		if attempt > 0 {
			category = journal.BudgetRetry
		}
		req := provider.NativeCompactionRequest{
			Messages:        msgs,
			Focus:           focus,
			MaxOutputTokens: maxOut,
		}
		payload, err := json.Marshal(req)
		if err != nil {
			return "", err
		}
		reserveTokens, err := e.auxiliaryReservation(len(payload), len(payload), maxOut)
		if err != nil {
			return "", err
		}
		chargeID, err := e.reserveBudget(category, reserveTokens)
		if err != nil {
			return "", err
		}
		out.SemanticGenerations++
		res, err := nc.Compact(ctx, req)
		if err == nil {
			if err := e.settleBudget(chargeID, category, res.Usage); err != nil {
				return "", err
			}
			text := strings.TrimSpace(res.Summary)
			if text == "" {
				return "", errors.New("native compaction returned empty summary")
			}
			return text, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		kind := provider.Classify(err)
		if (kind == provider.FailureTransient || kind == provider.FailureRate) && out.Retries < MaxTransientRetries && out.SemanticGenerations < MaxSemanticGenerations {
			out.Retries++
			continue
		}
		return "", err
	}
}

func (e *Engine) runGenericCompaction(ctx context.Context, groups [][]ContextItem, refs []string, focus string, maxOut int, out *CompactionOutcome) (string, error) {
	// Chunk groups chronologically along complete group boundaries.
	chunkBudget := max(2048, e.budget.Hard/2)
	chunks := chunkCompleteGroups(groups, chunkBudget)
	// Enforce max 3 semantic generations total per episode.
	if len(chunks) > MaxSemanticGenerations {
		return "", errors.New("summary requires more chunks than the semantic generation limit")
	}

	var anchored string
	for idx, chunk := range chunks {
		promptText := buildGenericSummaryPrompt(anchored, chunk, refs, focus, idx+1, len(chunks))
		text, err := e.runBoundedAuxiliaryCall(ctx, promptText, maxOut, journal.BudgetSummary, out, true)
		if err != nil {
			return "", err
		}
		anchored = text
	}
	if strings.TrimSpace(anchored) == "" {
		return "", errors.New("generic compaction produced empty summary")
	}
	return anchored, nil
}

func (e *Engine) runSemanticVerification(ctx context.Context, summary string, hardUsers []ContextItem, out *CompactionOutcome) (bool, error) {
	maxOut := clampOutputTokens(MaxVerificationOutputTokens, e.caps)
	var b strings.Builder
	b.WriteString("Verify whether this compaction summary accurately reflects the conversation without contradicting user instructions. Reply PASS or REJECT.\n\nSummary:\n")
	b.WriteString(summary)
	if len(hardUsers) > 0 {
		b.WriteString("\n\nProtected user inputs:\n")
		for _, u := range hardUsers {
			b.WriteString("- ")
			b.WriteString(itemText(u.Message))
			b.WriteByte('\n')
		}
	}
	out.Verifications++
	reply, err := e.runBoundedAuxiliaryCall(ctx, b.String(), maxOut, journal.BudgetVerification, out, false)
	if err != nil {
		return false, err
	}
	upper := strings.ToUpper(strings.TrimSpace(reply))
	return upper == "PASS", nil
}

func (e *Engine) runBoundedAuxiliaryCall(ctx context.Context, promptText string, maxOut int, category journal.BudgetCategory, out *CompactionOutcome, countAsSemantic bool) (string, error) {
	req := provider.CompletionRequest{
		Messages:        []provider.Message{provider.UserMessage(promptText)},
		Tools:           nil, // Tool-disabled bounded request.
		MaxOutputTokens: maxOut,
	}
	for attempt := 0; ; attempt++ {
		if countAsSemantic && out.SemanticGenerations >= MaxSemanticGenerations {
			return "", errors.New("semantic generation cap reached")
		}
		chargeCategory := category
		if attempt > 0 {
			chargeCategory = journal.BudgetRetry
		}
		prepared, reserveTokens, err := e.prepareAuxiliary(req)
		if err != nil {
			return "", err
		}
		chargeID, err := e.reserveBudget(chargeCategory, reserveTokens)
		if err != nil {
			return "", err
		}
		if countAsSemantic {
			out.SemanticGenerations++
		}
		text, finish, usage, err := streamBoundedText(ctx, prepared)
		if err == nil {
			if sErr := e.settleBudget(chargeID, chargeCategory, usage); sErr != nil {
				return "", sErr
			}
			if finish != provider.FinishStop {
				return "", fmt.Errorf("compaction candidate rejected: incomplete finish reason %q", finish)
			}
			trimmed := strings.TrimSpace(text)
			if trimmed == "" {
				return "", errors.New("compaction candidate rejected: empty output")
			}
			return trimmed, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		kind := provider.Classify(err)
		canRetry := (kind == provider.FailureTransient || kind == provider.FailureRate) &&
			out.Retries < MaxTransientRetries &&
			(!countAsSemantic || out.SemanticGenerations < MaxSemanticGenerations)
		if canRetry {
			out.Retries++
			continue
		}
		return "", err
	}
}

func (e *Engine) auxiliaryReservation(normalized, wire, maxOut int) (int64, error) {
	if normalized > e.byteLimit || wire <= 0 || wire > MaxWireBytes || wire > e.budget.Hard {
		return 0, errors.New("auxiliary request exceeds input limits")
	}
	return int64(wire) + InputTokenMargin + int64(maxOut), nil
}

// Measure and reserve the exact payload that will be sent, including the
// anchor, focus, recovery references, escaping and adapter framing.
func (e *Engine) prepareAuxiliary(req provider.CompletionRequest) (provider.Prepared, int64, error) {
	if e.backend == nil {
		return nil, 0, errors.New("provider unavailable")
	}
	size, err := Measure(req)
	if err != nil {
		return nil, 0, err
	}
	var prepared provider.Prepared = &legacyPrepared{backend: e.backend, request: req, bytes: size}
	if pp, ok := e.backend.(provider.PreparingProvider); ok {
		prepared, err = pp.Prepare(req)
		if err != nil {
			return nil, 0, err
		}
		if prepared == nil {
			return nil, 0, errors.New("invalid prepared auxiliary request")
		}
	}
	tokens, err := e.auxiliaryReservation(size, prepared.WireBytes(), req.MaxOutputTokens)
	return prepared, tokens, err
}

func streamBoundedText(ctx context.Context, prepared provider.Prepared) (string, provider.FinishReason, provider.Usage, error) {
	stream, err := prepared.Send(ctx)
	if err != nil {
		return "", "", provider.Usage{}, err
	}
	if stream == nil {
		return "", "", provider.Usage{}, errors.New("nil provider stream")
	}
	defer stream.Close()

	var text strings.Builder
	var finish provider.FinishReason
	var usage provider.Usage
	completed := false
	for stream.Next() {
		if completed {
			return "", "", provider.Usage{}, errors.New("unexpected event after auxiliary response completion")
		}
		ev := stream.Event()
		switch ev.Type {
		case provider.EventTextDelta:
			if len(ev.Text) > DefaultBytes-text.Len() {
				return "", "", provider.Usage{}, errors.New("auxiliary output exceeds byte limit")
			}
			text.WriteString(ev.Text)
		case provider.EventToolCallStart, provider.EventToolArgumentsDelta, provider.EventToolCallEnd:
			return "", "", provider.Usage{}, errors.New("malformed candidate: tool call emitted in tool-disabled request")
		case provider.EventResponseCompleted:
			completed = true
			finish = ev.FinishReason
			usage = ev.Usage
		}
	}
	if err := stream.Err(); err != nil {
		return "", "", provider.Usage{}, err
	}
	if !completed {
		return "", "", provider.Usage{}, errors.New("incomplete candidate stream")
	}
	return text.String(), finish, usage, nil
}

func (e *Engine) reserveBudget(category journal.BudgetCategory, tokens int64) (string, error) {
	if e.budgetJournal == nil || !e.scope.Valid() {
		return "", nil
	}
	if tokens <= 0 {
		tokens = 1
	}
	chargeID := "aux-" + rand.Text()
	err := e.budgetJournal.Append(journal.Record{
		FormatVersion: 2,
		RecordID:      chargeID + "-reserve",
		SessionID:     e.scope.SessionID,
		TaskID:        e.scope.TaskID,
		AgentID:       e.scope.AgentID,
		Kind:          journal.KindBudget,
		Budget: &journal.Budget{
			ChargeID:       chargeID,
			Category:       category,
			ReservedTokens: tokens,
		},
	})
	return chargeID, err
}

func (e *Engine) settleBudget(chargeID string, category journal.BudgetCategory, usage provider.Usage) error {
	if e.budgetJournal == nil || chargeID == "" || !usage.Known || !usage.Valid() {
		return nil
	}
	if usage.OutputTokens > math.MaxInt64-usage.InputTokens {
		return errors.New("reported token usage exceeds supported range")
	}
	used := usage.InputTokens + usage.OutputTokens
	return e.budgetJournal.Append(journal.Record{
		FormatVersion: 2,
		RecordID:      chargeID + "-usage",
		SessionID:     e.scope.SessionID,
		TaskID:        e.scope.TaskID,
		AgentID:       e.scope.AgentID,
		Kind:          journal.KindBudget,
		Budget: &journal.Budget{
			ChargeID:   chargeID,
			Category:   category,
			UsedTokens: &used,
		},
	})
}

func clampOutputTokens(capLimit int, caps provider.Capabilities) int {
	out := capLimit
	if caps.Generation > 0 && caps.Generation < out {
		out = caps.Generation
	}
	if caps.Output > 0 && caps.Output < out {
		out = caps.Output
	}
	if out <= 0 {
		return capLimit
	}
	return out
}

// stripReasoning removes private ContentReasoning before sending history to a
// generic summarizer.
func stripReasoning(m provider.Message) provider.Message {
	cloned := protocol.CloneMessages([]provider.Message{m})[0]
	cloned.Content = slices.DeleteFunc(cloned.Content, func(b provider.ContentBlock) bool {
		return b.Kind == provider.ContentReasoning
	})
	return cloned
}

func chunkCompleteGroups(groups [][]ContextItem, chunkBudget int) [][][]ContextItem {
	var chunks [][][]ContextItem
	var current [][]ContextItem
	currentSize := 0
	for _, g := range groups {
		gSize := 0
		for _, item := range g {
			gSize += len(itemText(item.Message)) + 64
		}
		if len(current) > 0 && currentSize+gSize > chunkBudget {
			chunks = append(chunks, current)
			current = nil
			currentSize = 0
		}
		current = append(current, g)
		currentSize += gSize
	}
	if len(current) > 0 {
		chunks = append(chunks, current)
	}
	return chunks
}

func buildGenericSummaryPrompt(anchored string, chunk [][]ContextItem, refs []string, focus string, part, total int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Summarize the following conversation history concisely (chunk %d/%d). Preserve factual findings, file paths, errors, and recovery references. Do not emit tool calls.\n", part, total)
	if focus != "" {
		fmt.Fprintf(&b, "Focus: %s\n", focus)
	}
	if anchored != "" {
		b.WriteString("\nPrevious summary to update:\n")
		b.WriteString(anchored)
		b.WriteByte('\n')
	}
	b.WriteString("\nChronological history:\n")
	for _, g := range chunk {
		for _, item := range g {
			m := stripReasoning(item.Message)
			fmt.Fprintf(&b, "[%s id=%s ref=%s]: ", m.Role, item.ID, nonEmpty(item.RecoveryRef, item.ID))
			for _, block := range m.Content {
				switch block.Kind {
				case provider.ContentText:
					b.WriteString(block.Text)
				case provider.ContentToolCall:
					fmt.Fprintf(&b, "call %s(%s)", block.Call.Name, block.Call.ArgumentsJSON)
				case provider.ContentToolResult:
					fmt.Fprintf(&b, "result(%s, err=%v): %s", block.Result.CallID, block.Result.IsError, block.Result.Content)
				}
			}
			b.WriteByte('\n')
		}
	}
	if len(refs) > 0 {
		b.WriteString("\nAvailable recovery refs: ")
		b.WriteString(strings.Join(refs, ", "))
		b.WriteByte('\n')
	}
	return b.String()
}

func formatSummaryBlock(summary string, coveredGroups int, refs []string, focus string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Compacted context summary (groups=%d", coveredGroups)
	if focus != "" {
		fmt.Fprintf(&b, ", focus=%q", focus)
	}
	b.WriteString(")]\n")
	b.WriteString(summary)
	if len(refs) > 0 {
		b.WriteString("\n[Coverage recovery refs: ")
		b.WriteString(strings.Join(refs, ", "))
		b.WriteString("]")
	}
	return b.String()
}

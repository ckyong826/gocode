package contextengine

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

var (
	ErrProjectionFrozen     = errors.New("projection durability uncertain; reopen journal before continuing")
	ErrUnsupportedMigration = errors.New("unsupported cross-provider or version migration; full task continuity requires Phase 2A.3")
)

// ValidateMigrationSupport enforces the 2A.2 boundary: full task continuation
// and cross-provider opaque state migration remain rejected safely until 2A.3.
func ValidateMigrationSupport(previousProviderModel, currentProviderModel string, hasOpaqueContinuation bool) error {
	if hasOpaqueContinuation && previousProviderModel != "" && currentProviderModel != "" && previousProviderModel != currentProviderModel {
		return ErrUnsupportedMigration
	}
	return nil
}

func (e *Engine) verifyRecoveryRefs(items []ContextItem) error {
	if e.agentJournal == nil || !e.scope.Valid() {
		return nil
	}
	for _, id := range pinnedArtifactIDs(items) {
		// Verify artifact exists and is readable in this scope (or at least valid on disk).
		// Note: an artifact written via StoreArtifact before commit may not yet be in
		// scopeArtifacts until commit indexes PinnedArtifacts, so verify either authorized
		// read or valid pin existence if it matches one of the engine's own created artifacts.
		if _, err := e.agentJournal.ReadPrivateArtifactByID(e.scope, id); err == nil {
			continue
		} else if errors.Is(err, journal.ErrArtifactExpired) {
			return fmt.Errorf("emitted reference %s is expired", id)
		}
		if e.ownedArtifacts[id] {
			continue
		}
		return fmt.Errorf("emitted artifact reference %s is not authorized for recovery", id)
	}
	return nil
}

func (e *Engine) reductionCursor() int64 {
	if e.agentJournal == nil || !e.scope.Valid() {
		return e.sourceCursor
	}
	inputs := make(map[string]bool)
	for _, item := range e.items {
		if item.Kind == ItemUserInput {
			inputs[item.RecoveryRef] = true
		}
	}
	return e.agentJournal.ProjectionCursor(e.scope, e.sourceCursor, inputs)
}

// activateProjection validates all structural gates, durably persists the
// projection snapshot artifact + KindProjectionCommit (and optional episode
// record), and activates the candidate in memory ONLY after durable sync.
// If sync durability is uncertain, the engine freezes until reopen.
func (e *Engine) activateProjection(
	candidate []ContextItem,
	cursor int64,
	satisfiedSchedules []string,
	level string,
	status journal.CompactionStatus,
	reason string,
	episode *journal.CompactionEpisode,
) error {
	if e.frozen {
		return ErrProjectionFrozen
	}
	// Structural Gate 1: Hard protection verbatim preservation.
	if err := verifyHardProtection(e.items, candidate); err != nil {
		return err
	}
	// Structural Gate 2: Protocol & continuation validity.
	msgs := buildMessages(candidate)
	if err := protocol.ValidateRequestMessages(msgs); err != nil {
		return fmt.Errorf("projection protocol validation failed: %w", err)
	}
	// Structural Gate 3: Every emitted artifact ref has authorized recovery.
	if err := e.verifyRecoveryRefs(candidate); err != nil {
		return err
	}

	nextRev := e.projectionRev + 1
	pins := pinnedArtifactIDs(candidate)
	protIDs := protectedIDs(candidate)
	snap := ProjectionSnapshot{
		FormatVersion:        2,
		BaseRevision:         e.projectionRev,
		Revision:             nextRev,
		SourceCursor:         cursor,
		Items:                cloneContextItems(candidate),
		ProtectedIDs:         protIDs,
		PendingIDs:           slices.Clone(e.pending),
		AppliedDeliveryIDs:   slices.Clone(e.appliedDeliveries),
		SatisfiedScheduleIDs: slices.Clone(satisfiedSchedules),
		PinnedArtifacts:      pins,
		NoProgressCycles:     e.noProgressCycles,
		L3Exhausted:          e.l3Exhausted,
		LastL1Revision:       e.lastL1Revision,
		LastL1Ineffective:    e.lastL1Ineffective,
		ProviderModel:        e.providerModel(),
	}

	if e.historyOnly {
		history := e.v1Messages[e.prefix:]
		snap.HistoryCount = len(history)
		snap.HistoryDigest = transcriptDigest(history)
	}
	if e.agentJournal != nil && e.scope.Valid() {
		data, err := json.Marshal(snap)
		if err != nil {
			return err
		}
		if e.memoryPool != nil {
			if err := e.memoryPool.Acquire(e.scope.AgentID, int64(len(data))); err != nil {
				return err
			}
			defer e.memoryPool.Release(e.scope.AgentID, int64(len(data)))
		}
		epID := ""
		if episode != nil {
			epID = episode.EpisodeID
		}
		commitRec := journal.Record{
			FormatVersion: 2,
			RecordID:      fmt.Sprintf("proj-commit-%d-%s", nextRev, rand.Text()),
			SessionID:     e.scope.SessionID,
			TaskID:        e.scope.TaskID,
			AgentID:       e.scope.AgentID,
			Kind:          journal.KindProjectionCommit,
			ProjectionCommit: &journal.ProjectionCommit{
				BaseRevision:         e.projectionRev,
				Revision:             nextRev,
				SourceCursor:         cursor,
				ProtectedIDs:         protIDs,
				PendingIDs:           slices.Clone(e.pending),
				AppliedDeliveryIDs:   slices.Clone(e.appliedDeliveries),
				SatisfiedScheduleIDs: slices.Clone(satisfiedSchedules),
				PinnedArtifacts:      pins,
				EpisodeID:            epID,
			},
		}
		if err := e.agentJournal.AppendProjectionCommit(commitRec, data); err != nil {
			if e.agentJournal.IsBlocked() {
				e.frozen = true
				return errors.Join(ErrProjectionFrozen, err)
			}
			return err
		}
		if episode != nil {
			epCopy := *episode
			epCopy.BaseRevision = e.projectionRev
			epCopy.NewRevision = nextRev
			epCopy.SourceCursor = cursor
			if err := e.persistEpisode(epCopy); err != nil {
				return err
			}
		}
	}

	// Activate in memory ONLY after durable sync succeeded.
	e.items = cloneContextItems(candidate)
	e.projectionRev = nextRev
	e.sourceCursor = cursor
	e.request.Messages = msgs
	e.countedMessages = 0
	e.normalizedBytes = 0
	e.calibrationBase = nil
	e.calibrated = 0
	e.revision++
	e.lastEpisodeLevel = level
	e.lastEpisodeStatus = status
	e.lastEpisodeReason = reason
	e.clearSatisfiedPendingSchedules(satisfiedSchedules)
	return nil
}

func (e *Engine) persistEpisode(ep journal.CompactionEpisode) error {
	e.lastEpisodeLevel = ep.Level
	e.lastEpisodeStatus = ep.Status
	e.lastEpisodeReason = ep.Reason
	switch ep.Status {
	case journal.CompactionCompleted:
		e.stats.Completed++
	case journal.CompactionNoBenefit:
		e.stats.NoBenefit++
	case journal.CompactionFailed:
		e.stats.Failed++
	case journal.CompactionCancelled:
		e.stats.Cancelled++
	}
	e.clearSatisfiedPendingSchedules(ep.ScheduleIDs)
	if e.agentJournal == nil || !e.scope.Valid() {
		return nil
	}
	err := e.agentJournal.Append(journal.Record{
		FormatVersion:     2,
		RecordID:          "episode-" + ep.EpisodeID,
		SessionID:         e.scope.SessionID,
		TaskID:            e.scope.TaskID,
		AgentID:           e.scope.AgentID,
		Kind:              journal.KindCompactionEpisode,
		CompactionEpisode: &ep,
	})
	if err != nil && e.agentJournal.IsBlocked() {
		e.frozen = true
		return errors.Join(ErrProjectionFrozen, err)
	}
	return err
}

func transcriptDigest(messages []provider.Message) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, msg := range messages {
		// Provider messages contain only strings, booleans and slices.
		_ = enc.Encode(msg)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// restoreSessionSummary replaces only the covered prefix of the active request.
// The append-only transcript, current policy, new turns and task scope stay intact.
func (e *Engine) restoreSessionSummary(input Input) error {
	scope := e.scope
	scope.TaskID = input.SummaryTaskID
	if _, ok := e.agentJournal.LatestProjectionCommit(scope); !ok {
		return nil
	}
	replayed, err := ReplayFromJournal(e.agentJournal, scope, "")
	if err != nil {
		return err
	}
	snap := replayed.Snapshot
	n := snap.HistoryCount
	if n <= 0 || n > len(input.History) || transcriptDigest(input.History[:n]) != snap.HistoryDigest {
		// Unbound older snapshots and divergent histories cannot be reused.
		return nil
	}
	body := make([]ContextItem, 0, len(snap.Items))
	for _, item := range snap.Items {
		switch item.Kind {
		case ItemPolicy:
			continue
		case ItemSummary, ItemUserInput:
			if item.Message.Role != provider.RoleUser || item.ArtifactID != "" || len(item.ArtifactRefs) != 0 {
				return errors.New("invalid session summary item")
			}
		default:
			return errors.New("session summary cannot resume task execution")
		}
		if scope != e.scope {
			item.Scope = e.scopeString()
			item.RecoveryRef = ""
		}
		body = append(body, item)
	}
	if err := verifyHardProtection(e.items[e.prefix:e.prefix+n], body); err != nil {
		return err
	}
	e.items = slices.Replace(e.items, e.prefix, e.prefix+n, body...)
	e.request.Messages = buildMessages(e.items)
	return protocol.ValidateRequestMessages(e.request.Messages)
}

// ReplayedProjection holds the reconstructed active projection plus any
// pending compaction schedules and episode diagnostics recovered from disk.
type ReplayedProjection struct {
	Snapshot         ProjectionSnapshot
	PendingSchedules []journal.CompactionSchedule
	LastEpisode      *journal.CompactionEpisode
	ReplayedEvents   int
	UncertainOps     []string
}

// ReplayFromJournal reconstructs the active projection from the latest durable
// KindProjectionCommit and replays all applicable events with Sequence >
// commit.SourceCursor (NOT physical commit offset). It deduplicates stable IDs,
// preserves accepted inputs verbatim with ProtectionHard, never executes
// historical tools, and refreshes instructions if supplied.
func ReplayFromJournal(j *journal.Journal, scope journal.RecordScope, freshInstructions string) (*ReplayedProjection, error) {
	if j == nil || !scope.Valid() {
		return nil, errors.New("valid journal and scope are required for replay")
	}
	if j.IsBlocked() {
		return nil, ErrProjectionFrozen
	}
	var snap ProjectionSnapshot
	var afterSeq int64
	if commit, ok := j.LatestProjectionCommit(scope); ok {
		raw, err := j.ReadPrivateArtifactByID(scope, commit.ArtifactID)
		if err != nil {
			return nil, fmt.Errorf("load committed projection artifact: %w", err)
		}
		if err := json.Unmarshal(raw, &snap); err != nil {
			return nil, fmt.Errorf("decode committed projection snapshot: %w", err)
		}
		if snap.Revision != commit.Revision || snap.SourceCursor != commit.SourceCursor {
			return nil, errors.New("projection artifact does not match commit metadata")
		}
		afterSeq = commit.SourceCursor
	} else {
		snap.FormatVersion = 2
	}

	// Build dedup sets from committed snapshot.
	seenRecordIDs := make(map[string]bool)
	seenItemIDs := make(map[string]bool)
	seenCallIDs := make(map[string]bool)
	for _, item := range snap.Items {
		seenItemIDs[item.ID] = true
		if item.RecoveryRef != "" {
			seenRecordIDs[item.RecoveryRef] = true
		}
		for _, b := range item.Message.Content {
			if b.Kind == provider.ContentToolCall {
				seenCallIDs[b.Call.ID] = true
			}
			if b.Kind == provider.ContentToolResult {
				seenRecordIDs["call-result:"+b.Result.CallID] = true
			}
		}
	}

	// Replay applicable events strictly after SourceCursor (never physical commit position).
	records, err := j.RecordsAfter(scope, afterSeq)
	if err != nil {
		return nil, err
	}
	replayed := 0
	for _, rec := range records {
		if seenRecordIDs[rec.RecordID] {
			continue
		}
		switch rec.Kind {
		case journal.KindAcceptedInput:
			if rec.Input == nil {
				continue
			}
			itemID := "input:" + rec.RecordID
			if seenItemIDs[itemID] {
				continue
			}
			seenItemIDs[itemID] = true
			seenRecordIDs[rec.RecordID] = true
			snap.Items = append(snap.Items, ContextItem{
				ID:          itemID,
				Origin:      protocol.OriginUser,
				Scope:       scope.SessionID + "/" + scope.TaskID + "/" + scope.AgentID,
				RecoveryRef: rec.RecordID,
				Version:     1,
				Protection:  ProtectionHard,
				Kind:        ItemUserInput,
				Message:     provider.UserMessage(rec.Input.Text),
				SourceSeq:   rec.Sequence,
			})
			replayed++
		case journal.KindCompletedResponse:
			if rec.Response == nil {
				continue
			}
			itemID := "resp:" + rec.RecordID
			if seenItemIDs[itemID] {
				continue
			}
			// Dedup tool call IDs so historical responses are never duplicated.
			dupCall := false
			for _, b := range rec.Response.Content {
				if b.Kind == provider.ContentToolCall && seenCallIDs[b.Call.ID] {
					dupCall = true
					break
				}
			}
			if dupCall {
				continue
			}
			for _, b := range rec.Response.Content {
				if b.Kind == provider.ContentToolCall {
					seenCallIDs[b.Call.ID] = true
				}
			}
			seenItemIDs[itemID] = true
			seenRecordIDs[rec.RecordID] = true
			groupID := ""
			for _, b := range rec.Response.Content {
				if b.Kind == provider.ContentToolCall {
					groupID = "group:" + rec.RecordID
					break
				}
			}
			snap.Items = append(snap.Items, ContextItem{
				ID:          itemID,
				Origin:      protocol.OriginModel,
				Scope:       scope.SessionID + "/" + scope.TaskID + "/" + scope.AgentID,
				RecoveryRef: rec.RecordID,
				Version:     1,
				Protection:  ProtectionOrdinary,
				Kind:        ItemAssistant,
				Message:     protocol.CloneMessages([]provider.Message{*rec.Response})[0],
				GroupID:     groupID,
				SourceSeq:   rec.Sequence,
			})
			replayed++
		case journal.KindOutcome, journal.KindToolResult:
			if rec.Outcome == nil || rec.Outcome.ToolCallID == "" {
				continue
			}
			if seenRecordIDs["call-result:"+rec.Outcome.ToolCallID] {
				continue
			}
			seenRecordIDs["call-result:"+rec.Outcome.ToolCallID] = true
			seenRecordIDs[rec.RecordID] = true
			content := rec.Outcome.Message
			if rec.Outcome.ArtifactID != "" {
				if data, err := j.ReadPrivateArtifactByID(scope, rec.Outcome.ArtifactID); err == nil {
					content = string(data)
				} else if errors.Is(err, journal.ErrArtifactExpired) {
					content = fmt.Sprintf("[expired artifact ref=%s]", rec.Outcome.ArtifactID)
				}
			}
			if len(content) > DefaultOffloadThreshold && rec.Outcome.ArtifactID != "" {
				content = fmt.Sprintf("[offloaded tool output: bytes=%d truncated=true ref=%s]\n%s",
					rec.Outcome.ArtifactBytes, rec.Outcome.ArtifactID, boundedPreview(content, DefaultOffloadPreviewBytes))
			}
			// Find matching assistant group ID if present.
			groupID := ""
			for i := len(snap.Items) - 1; i >= 0; i-- {
				for _, b := range snap.Items[i].Message.Content {
					if b.Kind == provider.ContentToolCall && b.Call.ID == rec.Outcome.ToolCallID {
						groupID = snap.Items[i].GroupID
						break
					}
				}
				if groupID != "" {
					break
				}
			}
			snap.Items = append(snap.Items, ContextItem{
				ID:              "tool:" + rec.RecordID,
				Origin:          protocol.OriginTool,
				Scope:           scope.SessionID + "/" + scope.TaskID + "/" + scope.AgentID,
				RecoveryRef:     rec.RecordID,
				ArtifactID:      rec.Outcome.ArtifactID,
				ArtifactBytes:   rec.Outcome.ArtifactBytes,
				Version:         1,
				Protection:      ProtectionOrdinary,
				Kind:            ItemToolResult,
				Message:         provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: provider.ToolResult{CallID: rec.Outcome.ToolCallID, Content: content, IsError: !rec.Outcome.Success}}}},
				FailureEvidence: !rec.Outcome.Success,
				GroupID:         groupID,
				SourceSeq:       rec.Sequence,
			})
			replayed++
		case journal.KindCompactionEpisode:
			if rec.CompactionEpisode != nil {
				snap.NoProgressCycles = rec.CompactionEpisode.NoProgressCycles
				snap.L3Exhausted = rec.CompactionEpisode.L3Exhausted
				if rec.CompactionEpisode.ProviderModel != "" {
					snap.ProviderModel = rec.CompactionEpisode.ProviderModel
				}
			}
		}
		if rec.Sequence > snap.SourceCursor {
			snap.SourceCursor = rec.Sequence
		}
	}

	// Refresh instructions in the projection without losing protected user inputs.
	if strings.TrimSpace(freshInstructions) != "" {
		replaced := false
		for i := range snap.Items {
			if snap.Items[i].Kind == ItemPolicy {
				snap.Items[i].Message = provider.Message{
					Role:    provider.RoleSystem,
					Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: freshInstructions}},
				}
				snap.Items[i].Version++
				replaced = true
				break
			}
		}
		if !replaced {
			policy := ContextItem{
				ID:         "policy:root",
				Origin:     protocol.OriginLocal,
				Scope:      scope.SessionID + "/" + scope.TaskID + "/" + scope.AgentID,
				Version:    1,
				Protection: ProtectionHard,
				Kind:       ItemPolicy,
				Message: provider.Message{
					Role:    provider.RoleSystem,
					Content: []provider.ContentBlock{{Kind: provider.ContentText, Text: freshInstructions}},
				},
			}
			snap.Items = append([]ContextItem{policy}, snap.Items...)
		}
	}
	snap.ProtectedIDs = protectedIDs(snap.Items)
	snap.PinnedArtifacts = pinnedArtifactIDs(snap.Items)

	out := &ReplayedProjection{
		Snapshot:         snap,
		PendingSchedules: j.PendingSchedules(scope),
		ReplayedEvents:   replayed,
		UncertainOps:     j.UncertainOperations(),
	}
	if ep, ok := j.LastEpisode(scope); ok {
		epCopy := ep
		out.LastEpisode = &epCopy
	}
	return out, nil
}

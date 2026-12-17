package journal

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
)

// RecordKind classifies durable v2 journal entries. Per-token deltas are never
// persisted to the journal.
type RecordKind string

const (
	KindHeader            RecordKind = "header"
	KindUserInput         RecordKind = "user_input"
	KindAssistantResponse RecordKind = "assistant_response"
	KindOperationIntent   RecordKind = "operation_intent"
	KindOperationStart    RecordKind = "operation_start"
	KindOperationOutcome  RecordKind = "operation_outcome"
	KindBudgetCharge      RecordKind = "budget_charge"
	KindProjectionCommit  RecordKind = "projection_commit"
	KindCompactionEpisode RecordKind = "compaction_episode"
	KindRecovery          RecordKind = "recovery"
	KindTerminal          RecordKind = "terminal"
)

// OperationState tracks the durable lifecycle of a tool or side-effecting call.
type OperationState string

const (
	StateIntent    OperationState = "intent"
	StateStarted   OperationState = "started"
	StateSucceeded OperationState = "succeeded"
	StateFailed    OperationState = "failed"
	StateUncertain OperationState = "uncertain"
	StateCancelled OperationState = "cancelled"
)

// ChargeCategory separates bounded root-ledger accounting buckets.
type ChargeCategory string

const (
	ChargeOrdinary      ChargeCategory = "ordinary"
	ChargeNativeCompact ChargeCategory = "native_compact"
	ChargeSummary       ChargeCategory = "summary"
	ChargeVerification  ChargeCategory = "verification"
	ChargeRetry         ChargeCategory = "retry"
	ChargeHandover      ChargeCategory = "handover"
)

var safeIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidID reports whether id is a safe, bounded identifier suitable for paths
// and cross-record references.
func ValidID(id string) bool {
	return safeIDPattern.MatchString(id)
}

// Record is one durable JSONL v2 journal entry.
type Record struct {
	Version           int                   `json:"version"`
	Sequence          uint64                `json:"sequence"`
	RecordID          string                `json:"record_id"`
	SessionID         string                `json:"session_id"`
	TaskID            string                `json:"task_id,omitempty"`
	AgentID           string                `json:"agent_id"`
	OperationID       string                `json:"operation_id,omitempty"`
	Kind              RecordKind            `json:"kind"`
	Origin            protocol.Origin       `json:"origin,omitempty"`
	Time              time.Time             `json:"time"`
	Workspace         string                `json:"workspace,omitempty"`
	SourceV1ID        string                `json:"source_v1_id,omitempty"`
	Prompt            string                `json:"prompt,omitempty"`
	Message           *provider.Message     `json:"message,omitempty"`
	FinishReason      provider.FinishReason `json:"finish_reason,omitempty"`
	Usage             provider.Usage        `json:"usage,omitempty"`
	ToolName          string                `json:"tool_name,omitempty"`
	ArgumentsJSON     string                `json:"arguments_json,omitempty"`
	GuidanceVersion   string                `json:"guidance_version,omitempty"`
	Generation        uint64                `json:"generation,omitempty"`
	ReadOnly          bool                  `json:"read_only,omitempty"`
	State             OperationState        `json:"state,omitempty"`
	ArtifactID        string                `json:"artifact_id,omitempty"`
	ChargeID          string                `json:"charge_id,omitempty"`
	Category          ChargeCategory        `json:"category,omitempty"`
	Ceiling           int64                 `json:"ceiling,omitempty"`
	Actual            int64                 `json:"actual,omitempty"`
	KnownUsage        bool                  `json:"known_usage,omitempty"`
	Reconciled        bool                  `json:"reconciled,omitempty"`
	BaseRevision      uint64                `json:"base_revision,omitempty"`
	Revision          uint64                `json:"revision,omitempty"`
	SourceCursor      uint64                `json:"source_cursor,omitempty"`
	ProtectedIDs      []string              `json:"protected_ids,omitempty"`
	PendingIDs        []string              `json:"pending_ids,omitempty"`
	AppliedDeliveries []string              `json:"applied_deliveries,omitempty"`
	SatisfiedScheds   []string              `json:"satisfied_schedules,omitempty"`
	EpisodeID         string                `json:"episode_id,omitempty"`
	EpisodeStatus     string                `json:"episode_status,omitempty"`
	EpisodeAttempts   int                   `json:"episode_attempts,omitempty"`
	NoProgressCycles  int                   `json:"no_progress_cycles,omitempty"`
	Reason            string                `json:"reason,omitempty"`
	Uncertain         bool                  `json:"uncertain,omitempty"`
}

// PortableView is the strict allowlist returned by direct record lookup,
// search, and pagination. Private reasoning, opaque continuation handles,
// secrets, and internal authorization state are excluded.
type PortableView struct {
	Sequence      uint64                `json:"sequence"`
	RecordID      string                `json:"record_id"`
	SessionID     string                `json:"session_id"`
	TaskID        string                `json:"task_id,omitempty"`
	AgentID       string                `json:"agent_id"`
	OperationID   string                `json:"operation_id,omitempty"`
	Kind          RecordKind            `json:"kind"`
	Origin        protocol.Origin       `json:"origin,omitempty"`
	Time          time.Time             `json:"time"`
	Prompt        string                `json:"prompt,omitempty"`
	Message       *provider.Message     `json:"message,omitempty"`
	FinishReason  provider.FinishReason `json:"finish_reason,omitempty"`
	ToolName      string                `json:"tool_name,omitempty"`
	State         OperationState        `json:"state,omitempty"`
	ArtifactID    string                `json:"artifact_id,omitempty"`
	Revision      uint64                `json:"revision,omitempty"`
	SourceCursor  uint64                `json:"source_cursor,omitempty"`
	EpisodeID     string                `json:"episode_id,omitempty"`
	EpisodeStatus string                `json:"episode_status,omitempty"`
	Reason        string                `json:"reason,omitempty"`
	Uncertain     bool                  `json:"uncertain,omitempty"`
}

// ProjectPortable builds a PortableView from r using a strict field allowlist.
// Provider-private reasoning blocks are stripped from assistant messages.
func ProjectPortable(r Record) PortableView {
	view := PortableView{
		Sequence:      r.Sequence,
		RecordID:      r.RecordID,
		SessionID:     r.SessionID,
		TaskID:        r.TaskID,
		AgentID:       r.AgentID,
		OperationID:   r.OperationID,
		Kind:          r.Kind,
		Origin:        r.Origin,
		Time:          r.Time,
		Prompt:        r.Prompt,
		FinishReason:  r.FinishReason,
		ToolName:      r.ToolName,
		State:         r.State,
		ArtifactID:    r.ArtifactID,
		Revision:      r.Revision,
		SourceCursor:  r.SourceCursor,
		EpisodeID:     r.EpisodeID,
		EpisodeStatus: r.EpisodeStatus,
		Reason:        r.Reason,
		Uncertain:     r.Uncertain,
	}
	if r.Message != nil {
		msg := provider.Message{Role: r.Message.Role}
		for _, block := range r.Message.Content {
			if block.Kind == provider.ContentReasoning {
				continue
			}
			msg.Content = append(msg.Content, block)
		}
		view.Message = &msg
	}
	return view
}

// DecodeRecord strictly decodes a single JSONL v2 line, rejecting unknown
// fields, unsupported schema versions, invalid identifiers, and malformed data.
func DecodeRecord(line []byte) (Record, error) {
	if !utf8.Valid(line) {
		return Record{}, ErrCorruptJournal
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var r Record
	if err := dec.Decode(&r); err != nil {
		return Record{}, errors.Join(ErrCorruptJournal, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Record{}, ErrCorruptJournal
	}
	if r.Version != FormatVersion {
		return Record{}, ErrUnsupportedVersion
	}
	if r.Sequence == 0 || !ValidID(r.RecordID) || !ValidID(r.SessionID) || !ValidID(r.AgentID) {
		return Record{}, ErrCorruptJournal
	}
	if r.TaskID != "" && !ValidID(r.TaskID) {
		return Record{}, ErrCorruptJournal
	}
	if r.OperationID != "" && !ValidID(r.OperationID) {
		return Record{}, ErrCorruptJournal
	}
	if r.ArtifactID != "" && !ValidID(r.ArtifactID) {
		return Record{}, ErrCorruptJournal
	}
	if r.EpisodeID != "" && !ValidID(r.EpisodeID) {
		return Record{}, ErrCorruptJournal
	}
	if r.Time.IsZero() || !r.Usage.Valid() {
		return Record{}, ErrCorruptJournal
	}
	switch r.Kind {
	case KindHeader:
		if strings.TrimSpace(r.Workspace) == "" {
			return Record{}, ErrCorruptJournal
		}
	case KindUserInput:
		if strings.TrimSpace(r.Prompt) == "" {
			return Record{}, ErrCorruptJournal
		}
	case KindAssistantResponse:
		if r.Message == nil || r.Message.Role != provider.RoleAssistant {
			return Record{}, ErrCorruptJournal
		}
	case KindOperationIntent, KindOperationStart, KindOperationOutcome:
		if r.OperationID == "" {
			return Record{}, ErrCorruptJournal
		}
	case KindBudgetCharge:
		if !ValidID(r.ChargeID) || r.Ceiling < 0 || r.Actual < 0 {
			return Record{}, ErrCorruptJournal
		}
	case KindProjectionCommit:
		if r.Revision == 0 {
			return Record{}, ErrCorruptJournal
		}
	case KindCompactionEpisode:
		if r.EpisodeID == "" {
			return Record{}, ErrCorruptJournal
		}
	case KindRecovery, KindTerminal:
	default:
		return Record{}, ErrCorruptJournal
	}
	return r, nil
}

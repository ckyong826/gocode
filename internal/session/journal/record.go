package journal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
)

type Intent struct {
	Tool       string `json:"tool"`
	Target     string `json:"target,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

type Start struct {
	Tool   string `json:"tool"`
	Target string `json:"target"`
	Detail string `json:"detail,omitempty"`
}

type Outcome struct {
	Effect        Effect `json:"effect"`
	Success       bool   `json:"success"`
	Message       string `json:"message,omitempty"`
	ArtifactID    string `json:"artifact_id,omitempty"`
	ArtifactBytes int64  `json:"artifact_bytes,omitempty"`
	ToolCallID    string `json:"tool_call_id,omitempty"`
}

type Input struct {
	Text string `json:"text"`
}

type Recovery struct {
	TruncatedBytes  int64 `json:"truncated_bytes"`
	LastValidOffset int64 `json:"last_valid_offset"`
}

// Legacy preserves validated migration evidence for private recovery.
type Legacy struct {
	SourceDigest   string `json:"source_digest,omitempty"`
	UnknownEffects bool   `json:"unknown_effects,omitempty"`
	TornBytes      int    `json:"torn_bytes,omitempty"`
	Line           int    `json:"line,omitempty"`
	Part           int    `json:"part,omitempty"`
	Data           []byte `json:"data,omitempty"`
}

type TerminalStatus string

const (
	TerminalCompleted TerminalStatus = "completed"
	TerminalFailed    TerminalStatus = "failed"
	TerminalCancelled TerminalStatus = "cancelled"
)

type Terminal struct {
	Status TerminalStatus `json:"status"`
	Reason string         `json:"reason,omitempty"`
}

type Budget struct {
	ChargeID       string         `json:"charge_id"`
	Category       BudgetCategory `json:"category,omitempty"`
	ReservedTokens int64          `json:"reserved_tokens,omitempty"`
	UsedTokens     *int64         `json:"used_tokens,omitempty"`
}

type ProjectionCommit struct {
	BaseRevision         uint64   `json:"base_revision"`
	Revision             uint64   `json:"revision"`
	SourceCursor         int64    `json:"source_cursor"`
	ArtifactID           string   `json:"artifact_id"`
	ArtifactBytes        int64    `json:"artifact_bytes"`
	ProtectedIDs         []string `json:"protected_ids,omitempty"`
	PendingIDs           []string `json:"pending_ids,omitempty"`
	AppliedDeliveryIDs   []string `json:"applied_delivery_ids,omitempty"`
	SatisfiedScheduleIDs []string `json:"satisfied_schedule_ids,omitempty"`
	PinnedArtifacts      []string `json:"pinned_artifacts,omitempty"`
	EpisodeID            string   `json:"episode_id,omitempty"`
}

type CompactionOrigin string

const (
	CompactionManual    CompactionOrigin = "manual"
	CompactionModel     CompactionOrigin = "model"
	CompactionMandatory CompactionOrigin = "mandatory"
)

type CompactionSchedule struct {
	ScheduleID   string           `json:"schedule_id"`
	Origin       CompactionOrigin `json:"origin"`
	Focus        string           `json:"focus,omitempty"`
	ToolCallID   string           `json:"tool_call_id,omitempty"`
	CoalescedIDs []string         `json:"coalesced_ids,omitempty"`
}

type CompactionStatus string

const (
	CompactionCompleted CompactionStatus = "completed"
	CompactionNoBenefit CompactionStatus = "no_benefit"
	CompactionFailed    CompactionStatus = "failed"
	CompactionCancelled CompactionStatus = "cancelled"
)

type CompactionEpisode struct {
	EpisodeID           string           `json:"episode_id"`
	ScheduleIDs         []string         `json:"schedule_ids,omitempty"`
	Level               string           `json:"level"`
	Status              CompactionStatus `json:"status"`
	Reason              string           `json:"reason,omitempty"`
	SourceCursor        int64            `json:"source_cursor"`
	BaseRevision        uint64           `json:"base_revision"`
	NewRevision         uint64           `json:"new_revision,omitempty"`
	ProtectedIdentity   string           `json:"protected_identity,omitempty"`
	SemanticGenerations int              `json:"semantic_generations,omitempty"`
	Verifications       int              `json:"verifications,omitempty"`
	Retries             int              `json:"retries,omitempty"`
	NoProgressCycles    int              `json:"no_progress_cycles,omitempty"`
	L3Exhausted         bool             `json:"l3_exhausted,omitempty"`
	ProviderModel       string           `json:"provider_model,omitempty"`
}

type ArtifactExpire struct {
	ArtifactIDs []string `json:"artifact_ids"`
	Reason      string   `json:"reason,omitempty"`
}

type RecordKind string

const (
	KindAcceptedInput      RecordKind = "accepted_input"
	KindCompletedResponse  RecordKind = "completed_response"
	KindIntent             RecordKind = "intent"
	KindStart              RecordKind = "start"
	KindOutcome            RecordKind = "outcome"
	KindRecovery           RecordKind = "recovery"
	KindTerminal           RecordKind = "terminal"
	KindBudget             RecordKind = "budget"
	KindBudgetLimit        RecordKind = "budget_limit"
	KindLegacy             RecordKind = "legacy"
	KindToolResult         RecordKind = "tool_result"
	KindProjectionCommit   RecordKind = "projection_commit"
	KindCompactionSchedule RecordKind = "compaction_schedule"
	KindCompactionEpisode  RecordKind = "compaction_episode"
	KindArtifactExpire     RecordKind = "artifact_expire"
	KindTaskUpdated        RecordKind = "task_updated"
	KindBudgetAllowance    RecordKind = "budget_allowance"
)

type Effect string

const (
	EffectNoChange  Effect = "no_change"
	EffectChanged   Effect = "changed"
	EffectUnknown   Effect = "unknown"
	EffectCompleted Effect = "completed"
)

type Record struct {
	FormatVersion      int                    `json:"format_version"`
	Sequence           int64                  `json:"sequence"`
	RecordID           string                 `json:"record_id"`
	SessionID          string                 `json:"session_id,omitempty"`
	TaskID             string                 `json:"task_id,omitempty"`
	AgentID            string                 `json:"agent_id,omitempty"`
	OperationID        string                 `json:"operation_id,omitempty"`
	Kind               RecordKind             `json:"kind"`
	Intent             *Intent                `json:"intent,omitempty"`
	Start              *Start                 `json:"start,omitempty"`
	Outcome            *Outcome               `json:"outcome,omitempty"`
	Input              *Input                 `json:"input,omitempty"`
	Response           *provider.Message      `json:"response,omitempty"`
	Recovery           *Recovery              `json:"recovery,omitempty"`
	Terminal           *Terminal              `json:"terminal,omitempty"`
	Budget             *Budget                `json:"budget,omitempty"`
	TokenLimit         int64                  `json:"token_limit,omitempty"`
	CallLimits         map[BudgetCategory]int `json:"call_limits,omitempty"`
	Legacy             *Legacy                `json:"legacy,omitempty"`
	ProjectionCommit   *ProjectionCommit      `json:"projection_commit,omitempty"`
	CompactionSchedule *CompactionSchedule    `json:"compaction_schedule,omitempty"`
	CompactionEpisode  *CompactionEpisode     `json:"compaction_episode,omitempty"`
	ArtifactExpire     *ArtifactExpire        `json:"artifact_expire,omitempty"`
	TaskUpdate         *TaskUpdate            `json:"task_update,omitempty"`
}

func ValidateRecord(r Record) error {
	if r.FormatVersion != 2 {
		return fmt.Errorf("unsupported format version: %d", r.FormatVersion)
	}
	if r.Sequence < 1 {
		return fmt.Errorf("invalid sequence: %d", r.Sequence)
	}
	if r.Kind != KindBudgetLimit && r.Kind != KindBudgetAllowance && len(r.CallLimits) != 0 {
		return fmt.Errorf("call limits require a budget limit or allowance record")
	}
	journalMetadata := r.Kind == KindRecovery || r.Kind == KindBudgetLimit || r.Kind == KindBudgetAllowance
	if r.RecordID == "" || (!journalMetadata && (r.SessionID == "" || r.TaskID == "" || r.AgentID == "")) {
		return fmt.Errorf("missing required fields")
	}
	payloadCount := 0
	for _, present := range [...]bool{
		r.Input != nil, r.Response != nil, r.Intent != nil, r.Start != nil,
		r.Outcome != nil, r.Recovery != nil, r.Terminal != nil, r.Budget != nil,
		r.TokenLimit != 0, r.Legacy != nil, r.ProjectionCommit != nil,
		r.CompactionSchedule != nil, r.CompactionEpisode != nil, r.ArtifactExpire != nil,
		r.TaskUpdate != nil,
	} {
		if present {
			payloadCount++
		}
	}
	switch r.Kind {
	case KindTaskUpdated:
		if r.TaskUpdate == nil || payloadCount != 1 || r.OperationID != "" {
			return fmt.Errorf("task_updated requires only a task_update payload and no operation ID")
		}
		return validateTaskUpdate(*r.TaskUpdate)
	case KindBudgetAllowance:
		if r.TokenLimit <= 0 || payloadCount != 1 || r.OperationID != "" ||
			r.SessionID != "" || r.TaskID != "" || r.AgentID != "" {
			return fmt.Errorf("budget allowance record requires only a positive token limit delta and no scope IDs")
		}
		for category, limit := range r.CallLimits {
			if !category.valid() || limit <= 0 {
				return fmt.Errorf("invalid budget allowance call limit")
			}
		}
		return nil
	case KindProjectionCommit:
		if r.ProjectionCommit == nil || payloadCount != 1 || r.OperationID != "" {
			return fmt.Errorf("projection commit requires only a projection commit payload and no operation ID")
		}
		c := r.ProjectionCommit
		if c.Revision == 0 || c.Revision <= c.BaseRevision || c.SourceCursor < 0 {
			return fmt.Errorf("invalid projection commit revision or cursor")
		}
		if err := validateArtifactIDAndSize(c.ArtifactID, c.ArtifactBytes); err != nil {
			return err
		}
		for _, id := range c.PinnedArtifacts {
			if err := validateArtifactID(id); err != nil {
				return err
			}
		}
		return nil
	case KindCompactionSchedule:
		if r.CompactionSchedule == nil || payloadCount != 1 || r.OperationID != "" {
			return fmt.Errorf("compaction schedule requires only a schedule payload and no operation ID")
		}
		s := r.CompactionSchedule
		if strings.TrimSpace(s.ScheduleID) == "" {
			return fmt.Errorf("compaction schedule requires a schedule ID")
		}
		switch s.Origin {
		case CompactionManual, CompactionModel, CompactionMandatory:
		default:
			return fmt.Errorf("invalid compaction origin: %q", s.Origin)
		}
		if s.Origin == CompactionModel && strings.TrimSpace(s.ToolCallID) == "" {
			return fmt.Errorf("model compaction schedule requires a tool call ID")
		}
		if len(s.Focus) > 4096 || !utf8.ValidString(s.Focus) {
			return fmt.Errorf("invalid compaction focus")
		}
		return nil
	case KindCompactionEpisode:
		if r.CompactionEpisode == nil || payloadCount != 1 || r.OperationID != "" {
			return fmt.Errorf("compaction episode requires only an episode payload and no operation ID")
		}
		e := r.CompactionEpisode
		if strings.TrimSpace(e.EpisodeID) == "" || strings.TrimSpace(e.Level) == "" || e.SourceCursor < 0 ||
			e.SemanticGenerations < 0 || e.SemanticGenerations > 3 ||
			e.Verifications < 0 || e.Verifications > 1 ||
			e.Retries < 0 || e.Retries > 2 || e.NoProgressCycles < 0 {
			return fmt.Errorf("invalid compaction episode metadata")
		}
		switch e.Status {
		case CompactionCompleted, CompactionNoBenefit, CompactionFailed, CompactionCancelled:
			return nil
		default:
			return fmt.Errorf("invalid compaction episode status: %q", e.Status)
		}
	case KindArtifactExpire:
		if r.ArtifactExpire == nil || payloadCount != 1 || r.OperationID != "" || len(r.ArtifactExpire.ArtifactIDs) == 0 {
			return fmt.Errorf("artifact expire requires artifact IDs and no operation ID")
		}
		for _, id := range r.ArtifactExpire.ArtifactIDs {
			if err := validateArtifactID(id); err != nil {
				return err
			}
		}
		return nil
	case KindToolResult:
		if r.Outcome == nil || payloadCount != 1 || r.OperationID != "" ||
			strings.TrimSpace(r.Outcome.ToolCallID) == "" || r.Outcome.Effect != EffectNoChange {
			return fmt.Errorf("tool result requires a call ID and a no-change outcome without an operation ID")
		}
		return validateArtifactRef(*r.Outcome)
	case KindLegacy:
		if r.Legacy == nil || payloadCount != 1 || r.OperationID != "" {
			return fmt.Errorf("legacy record requires only migration evidence and no operation ID")
		}
		l := r.Legacy
		if l.SourceDigest != "" {
			if len(l.SourceDigest) != 64 || l.Line != 0 || l.Part != 0 || len(l.Data) != 0 || l.TornBytes < 0 {
				return fmt.Errorf("invalid legacy migration metadata")
			}
		} else if l.Line < 1 || l.Part < 1 || len(l.Data) == 0 || l.TornBytes != 0 || l.UnknownEffects {
			return fmt.Errorf("invalid legacy migration data")
		}
		return nil
	case KindBudgetLimit:
		if r.TokenLimit <= 0 || payloadCount != 1 || r.OperationID != "" ||
			r.SessionID != "" || r.TaskID != "" || r.AgentID != "" {
			return fmt.Errorf("budget limit record requires only a positive token limit and no scope IDs")
		}
		for category, limit := range r.CallLimits {
			if !category.valid() || limit <= 0 {
				return fmt.Errorf("invalid budget call limit")
			}
		}
		return nil
	case KindBudget:
		if r.Budget == nil || payloadCount != 1 || r.OperationID != "" {
			return fmt.Errorf("budget record requires only a budget payload and no operation ID")
		}
		budget := r.Budget
		if strings.TrimSpace(budget.ChargeID) == "" {
			return fmt.Errorf("budget record requires a charge ID")
		}
		if budget.Category != "" && !budget.Category.valid() {
			return fmt.Errorf("invalid budget category")
		}
		if budget.UsedTokens == nil {
			if budget.ReservedTokens <= 0 {
				return fmt.Errorf("budget reservation requires a positive token count")
			}
		} else if budget.ReservedTokens != 0 || *budget.UsedTokens < 0 {
			return fmt.Errorf("budget usage requires a nonnegative token count and no reservation")
		}
		return nil
	case KindTerminal:
		if r.Terminal == nil || payloadCount != 1 || r.OperationID != "" {
			return fmt.Errorf("terminal record requires only a terminal payload and no operation ID")
		}
		switch r.Terminal.Status {
		case TerminalCompleted, TerminalFailed, TerminalCancelled:
			return nil
		default:
			return fmt.Errorf("invalid terminal status: %q", r.Terminal.Status)
		}
	case KindRecovery:
		if r.Recovery == nil || payloadCount != 1 || r.OperationID != "" ||
			r.SessionID != "" || r.TaskID != "" || r.AgentID != "" {
			return fmt.Errorf("journal recovery requires only a recovery payload and no scope IDs")
		}
		if r.Recovery.TruncatedBytes <= 0 || r.Recovery.LastValidOffset < 0 {
			return fmt.Errorf("invalid journal recovery byte counts")
		}
		return nil
	case KindAcceptedInput:
		if r.Input == nil || payloadCount != 1 || r.OperationID != "" {
			return fmt.Errorf("accepted input requires only an input payload and no operation ID")
		}
		if r.Input.Text == "" || !utf8.ValidString(r.Input.Text) {
			return fmt.Errorf("accepted input requires nonempty UTF-8 text")
		}
		return nil
	case KindCompletedResponse:
		if r.Response == nil || payloadCount != 1 || r.OperationID != "" {
			return fmt.Errorf("completed response requires only a response payload and no operation ID")
		}
		if err := protocol.ValidateAssistant(*r.Response, nil); err != nil {
			return fmt.Errorf("invalid completed response: %w", err)
		}
		for _, block := range r.Response.Content {
			if block.Kind != provider.ContentText && block.Kind != provider.ContentToolCall {
				return fmt.Errorf("completed response can only contain text and tool calls")
			}
		}
		return nil
	}
	if r.OperationID == "" || r.Input != nil || r.Response != nil {
		return fmt.Errorf("operation record requires an operation ID and no conversation payload")
	}
	switch r.Kind {
	case KindIntent:
		if r.Intent == nil || payloadCount != 1 {
			return fmt.Errorf("intent record requires only an intent payload")
		}
		if strings.TrimSpace(r.Intent.Tool) == "" {
			return fmt.Errorf("intent record requires a tool name")
		}
	case KindStart:
		if r.Start == nil || payloadCount != 1 {
			return fmt.Errorf("start record requires only a start payload")
		}
	case KindOutcome:
		if r.Outcome == nil || payloadCount != 1 {
			return fmt.Errorf("outcome record requires only an outcome payload")
		}
		if err := validateArtifactRef(*r.Outcome); err != nil {
			return err
		}
		switch r.Outcome.Effect {
		case EffectNoChange, EffectChanged, EffectUnknown, EffectCompleted:
		default:
			return fmt.Errorf("invalid outcome effect: %q", r.Outcome.Effect)
		}
	default:
		return fmt.Errorf("invalid kind: %s", r.Kind)
	}
	return nil
}

func DecodeRecord(line []byte) (Record, error) {
	if !utf8.Valid(line) {
		return Record{}, fmt.Errorf("invalid journal record UTF-8")
	}
	if err := protocol.ValidateUniqueJSONKeys(line); err != nil {
		return Record{}, fmt.Errorf("invalid journal record format: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	var r Record
	if err := decoder.Decode(&r); err != nil {
		return Record{}, fmt.Errorf("invalid record format: %w", err)
	}
	if len(bytes.Trim(line[decoder.InputOffset():], " \t\r\n")) != 0 {
		return Record{}, fmt.Errorf("unexpected data after journal record")
	}
	if err := ValidateRecord(r); err != nil {
		return Record{}, fmt.Errorf("invalid record: %w", err)
	}
	return r, nil
}

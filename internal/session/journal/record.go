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
	Effect  Effect `json:"effect"`
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

type Input struct {
	Text string `json:"text"`
}

type Recovery struct {
	TruncatedBytes  int64 `json:"truncated_bytes"`
	LastValidOffset int64 `json:"last_valid_offset"`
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
	ChargeID       string `json:"charge_id"`
	ReservedTokens int64  `json:"reserved_tokens,omitempty"`
	UsedTokens     *int64 `json:"used_tokens,omitempty"`
}

type RecordKind string

const (
	KindAcceptedInput     RecordKind = "accepted_input"
	KindCompletedResponse RecordKind = "completed_response"
	KindIntent            RecordKind = "intent"
	KindStart             RecordKind = "start"
	KindOutcome           RecordKind = "outcome"
	KindRecovery          RecordKind = "recovery"
	KindTerminal          RecordKind = "terminal"
	KindBudget            RecordKind = "budget"
	KindBudgetLimit       RecordKind = "budget_limit"
)

type Effect string

const (
	EffectNoChange Effect = "no_change"
	EffectChanged  Effect = "changed"
	EffectUnknown  Effect = "unknown"
)

type Record struct {
	FormatVersion int               `json:"format_version"`
	Sequence      int64             `json:"sequence"`
	RecordID      string            `json:"record_id"`
	SessionID     string            `json:"session_id,omitempty"`
	TaskID        string            `json:"task_id,omitempty"`
	AgentID       string            `json:"agent_id,omitempty"`
	OperationID   string            `json:"operation_id,omitempty"`
	Kind          RecordKind        `json:"kind"`
	Intent        *Intent           `json:"intent,omitempty"`
	Start         *Start            `json:"start,omitempty"`
	Outcome       *Outcome          `json:"outcome,omitempty"`
	Input         *Input            `json:"input,omitempty"`
	Response      *provider.Message `json:"response,omitempty"`
	Recovery      *Recovery         `json:"recovery,omitempty"`
	Terminal      *Terminal         `json:"terminal,omitempty"`
	Budget        *Budget           `json:"budget,omitempty"`
	TokenLimit    int64             `json:"token_limit,omitempty"`
}

func ValidateRecord(r Record) error {
	if r.FormatVersion != 2 {
		return fmt.Errorf("unsupported format version: %d", r.FormatVersion)
	}
	if r.Sequence < 1 {
		return fmt.Errorf("invalid sequence: %d", r.Sequence)
	}
	journalMetadata := r.Kind == KindRecovery || r.Kind == KindBudgetLimit
	if r.RecordID == "" || (!journalMetadata && (r.SessionID == "" || r.TaskID == "" || r.AgentID == "")) {
		return fmt.Errorf("missing required fields")
	}
	payloadCount := 0
	for _, present := range [...]bool{r.Input != nil, r.Response != nil, r.Intent != nil, r.Start != nil, r.Outcome != nil, r.Recovery != nil, r.Terminal != nil, r.Budget != nil, r.TokenLimit != 0} {
		if present {
			payloadCount++
		}
	}
	switch r.Kind {
	case KindBudgetLimit:
		if r.TokenLimit <= 0 || payloadCount != 1 || r.OperationID != "" ||
			r.SessionID != "" || r.TaskID != "" || r.AgentID != "" {
			return fmt.Errorf("budget limit record requires only a positive token limit and no scope IDs")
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
		switch r.Outcome.Effect {
		case EffectNoChange, EffectChanged, EffectUnknown:
		default:
			return fmt.Errorf("invalid outcome effect: %q", r.Outcome.Effect)
		}
	default:
		return fmt.Errorf("invalid kind: %s", r.Kind)
	}
	return nil
}

func DecodeRecord(line []byte) (Record, error) {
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

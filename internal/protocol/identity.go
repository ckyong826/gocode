package protocol

import "errors"

// Origin describes authority independently of any provider wire role.
type Origin string

const (
	OriginUser  Origin = "user"
	OriginModel Origin = "model"
	OriginTool  Origin = "tool"
	OriginLocal Origin = "harness"
)

// EventID identifies a record within a session/run stream. Legacy completed
// messages use their original ordinal; uncommitted events are run-local.
type EventID struct {
	Stream   string
	Sequence uint64
}

type EventIdentity struct {
	ID          EventID
	LogicalTurn uint64
	Origin      Origin
	Committed   bool
}

// ContinuationHandle is an opaque provider-owned reference, never portable
// conversation text. The v1 store cannot persist new handles; v2 will own
// durable references and migration.
type ContinuationHandle struct {
	Provider, Model, Dialect, Reference string
	LogicalTurn                         uint64
}

func (h ContinuationHandle) Compatible(provider, model, dialect string, turn uint64) error {
	if h.Reference == "" || h.Provider != provider || h.Model != model || h.Dialect != dialect || h.LogicalTurn != turn || turn == 0 {
		return errors.New("incompatible private continuation handle")
	}
	return nil
}

package contextengine

import (
	"errors"
	"slices"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

// ProtectionLevel classifies whether a context item can be reclaimed or
// summarized during reduction.
type ProtectionLevel uint8

const (
	ProtectionNone ProtectionLevel = iota
	ProtectionSoft                 // Evidence hints and failure evidence
	ProtectionHard                 // Policy, verbatim original user text, protocol obligations
)

// Item is one stable entry in the active context projection.
type Item struct {
	ID            string
	Origin        protocol.Origin
	Scope         string
	RecoveryRef   string // Durable journal record_id or artifact_id
	Version       uint64
	Protection    ProtectionLevel
	SourceSeq     uint64
	ContentKey    string
	ContentHash   string
	CallID        string
	GroupID       string
	Superseded    bool
	Offloaded     bool
	ArtifactID    string
	OriginalBytes int
	Truncated     bool
	IsError       bool
	Message       provider.Message
}

// ProjectionCommit represents an atomic revision transition backed by durable
// journal state.
type ProjectionCommit struct {
	BaseRevision      uint64
	Revision          uint64
	SourceCursor      uint64
	Items             []Item
	ProtectedIDs      []string
	PendingIDs        []string
	AppliedDeliveries []string
	SatisfiedScheds   []string
	Reason            string
}

var (
	ErrCompetingBase      = errors.New("competing projection base revision")
	ErrHardProtectionDrop = errors.New("cannot drop hard-protected context item")
	ErrMissingRecoveryRef = errors.New("reduced item lacks durable recovery reference")
	ErrProjectionFrozen   = errors.New("projection frozen after uncertain durable commit; reopen required")
)

// Projection owns the active reduced context items, atomic revision commits,
// and cursor-based replay of events arriving after SourceCursor.
type Projection struct {
	journal           *journal.Journal
	revision          uint64
	sourceCursor      uint64
	frozen            bool
	items             []Item
	protectedIDs      map[string]bool
	pendingIDs        []string
	appliedDeliveries map[string]bool
	satisfiedScheds   map[string]bool
	seenRecordIDs     map[string]bool
}

// NewProjection constructs an active projection optionally backed by a durable
// v2 journal.
func NewProjection(j *journal.Journal) *Projection {
	return &Projection{
		journal:           j,
		revision:          1,
		protectedIDs:      make(map[string]bool),
		appliedDeliveries: make(map[string]bool),
		satisfiedScheds:   make(map[string]bool),
		seenRecordIDs:     make(map[string]bool),
	}
}

// Revision returns the current active projection revision.
func (p *Projection) Revision() uint64 { return p.revision }

// SourceCursor returns the highest contiguous journal sequence covered by the
// active projection (never the physical commit position).
func (p *Projection) SourceCursor() uint64 { return p.sourceCursor }

// Frozen reports whether a durable commit sync failed and requires reopen.
func (p *Projection) Frozen() bool { return p.frozen }

// Append adds a new item directly to the live projection and advances the
// source cursor when the item came from a contiguous journal sequence.
func (p *Projection) Append(item Item) error {
	if p.frozen {
		return ErrProjectionFrozen
	}
	if item.ID == "" {
		return errors.New("context item ID required")
	}
	if p.seenRecordIDs[item.ID] {
		return nil
	}
	cloned := cloneItem(item)
	p.items = append(p.items, cloned)
	p.seenRecordIDs[cloned.ID] = true
	if cloned.Protection == ProtectionHard {
		p.protectedIDs[cloned.ID] = true
	}
	if cloned.SourceSeq > p.sourceCursor {
		p.sourceCursor = cloned.SourceSeq
	}
	p.revision++
	return nil
}

// Items returns a detached snapshot of active projection items.
func (p *Projection) Items() []Item {
	out := make([]Item, len(p.items))
	for i := range p.items {
		out[i] = cloneItem(p.items[i])
	}
	return out
}

// Messages returns detached normalized messages in active projection order.
func (p *Projection) Messages() []provider.Message {
	msgs := make([]provider.Message, 0, len(p.items))
	for _, it := range p.items {
		msgs = append(msgs, protocol.CloneMessages([]provider.Message{it.Message})[0])
	}
	return msgs
}

// Commit atomically validates base revision, hard-protection preservation, and
// durable recovery references, persists the commit to the journal before
// activation, and freezes the projection if durable sync is uncertain.
func (p *Projection) Commit(c ProjectionCommit) error {
	if p.frozen {
		return ErrProjectionFrozen
	}
	if c.BaseRevision != p.revision {
		return ErrCompetingBase
	}
	if c.Revision <= p.revision {
		return errors.New("projection revision must strictly advance")
	}
	if c.SourceCursor < p.sourceCursor {
		return errors.New("source cursor cannot move backwards")
	}

	present := make(map[string]bool, len(c.Items))
	for _, it := range c.Items {
		if it.ID == "" {
			return errors.New("projection item missing stable ID")
		}
		present[it.ID] = true
		if (it.Offloaded || it.Truncated) && it.RecoveryRef == "" {
			return ErrMissingRecoveryRef
		}
		if p.journal != nil && it.ArtifactID != "" && !p.journal.HasArtifact(it.ArtifactID) {
			return ErrMissingRecoveryRef
		}
	}
	// Hard-protected items (policy, verbatim original user text, obligations)
	// cannot be silently dropped during Phase 2A.2.
	for id := range p.protectedIDs {
		if !present[id] {
			return ErrHardProtectionDrop
		}
	}

	if p.journal != nil {
		if _, err := p.journal.RecordProjectionCommit(journal.ProjectionCommitInput{
			BaseRevision:      c.BaseRevision,
			Revision:          c.Revision,
			SourceCursor:      c.SourceCursor,
			ProtectedIDs:      c.ProtectedIDs,
			PendingIDs:        c.PendingIDs,
			AppliedDeliveries: c.AppliedDeliveries,
			SatisfiedScheds:   c.SatisfiedScheds,
			Reason:            c.Reason,
		}); err != nil {
			// Freeze on uncertain durable sync; caller must reopen and reconcile.
			p.frozen = true
			return errors.Join(ErrProjectionFrozen, err)
		}
	}

	nextItems := make([]Item, len(c.Items))
	nextSeen := make(map[string]bool, len(c.Items))
	nextProtected := make(map[string]bool, len(p.protectedIDs))
	for i := range c.Items {
		nextItems[i] = cloneItem(c.Items[i])
		nextSeen[nextItems[i].ID] = true
		if nextItems[i].Protection == ProtectionHard {
			nextProtected[nextItems[i].ID] = true
		}
	}
	for _, id := range c.ProtectedIDs {
		if present[id] {
			nextProtected[id] = true
		}
	}
	p.items = nextItems
	p.seenRecordIDs = nextSeen
	p.protectedIDs = nextProtected
	p.pendingIDs = slices.Clone(c.PendingIDs)
	for _, id := range c.AppliedDeliveries {
		p.appliedDeliveries[id] = true
	}
	for _, id := range c.SatisfiedScheds {
		p.satisfiedScheds[id] = true
	}
	p.sourceCursor = c.SourceCursor
	p.revision = c.Revision
	return nil
}

// ReplayAfterCursor replays applicable journal events strictly after
// SourceCursor (including user input accepted during reduction), deduplicating
// by stable RecordID and never executing historical tools.
func (p *Projection) ReplayAfterCursor(events []journal.Record) error {
	if p.frozen {
		return ErrProjectionFrozen
	}
	for _, ev := range events {
		if ev.Sequence <= p.sourceCursor {
			continue
		}
		if p.seenRecordIDs[ev.RecordID] {
			if ev.Sequence > p.sourceCursor {
				p.sourceCursor = ev.Sequence
			}
			continue
		}
		switch ev.Kind {
		case journal.KindUserInput:
			item := Item{
				ID:          ev.RecordID,
				Origin:      protocol.OriginUser,
				RecoveryRef: ev.RecordID,
				Version:     1,
				Protection:  ProtectionHard,
				SourceSeq:   ev.Sequence,
				Message:     provider.UserMessage(ev.Prompt),
			}
			if err := p.Append(item); err != nil {
				return err
			}
		case journal.KindAssistantResponse:
			if ev.Message == nil {
				continue
			}
			item := Item{
				ID:          ev.RecordID,
				Origin:      protocol.OriginModel,
				RecoveryRef: ev.RecordID,
				Version:     1,
				Protection:  ProtectionNone,
				SourceSeq:   ev.Sequence,
				Message:     protocol.CloneMessages([]provider.Message{*ev.Message})[0],
			}
			if err := p.Append(item); err != nil {
				return err
			}
		default:
			if ev.Sequence > p.sourceCursor {
				p.sourceCursor = ev.Sequence
			}
		}
	}
	return nil
}

func cloneItem(it Item) Item {
	out := it
	out.Message = protocol.CloneMessages([]provider.Message{it.Message})[0]
	return out
}

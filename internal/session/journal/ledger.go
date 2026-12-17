package journal

import (
	"errors"
	"sync"

	"github.com/ckyong826/gocode/internal/protocol"
)

// LedgerLimits bounds total conservative capacity and per-category dispatch
// counts in the root ledger.
type LedgerLimits struct {
	TotalCeiling  int64
	MaxByCategory map[ChargeCategory]int
}

// LedgerSnapshot is a detached view of the root capacity ledger.
type LedgerSnapshot struct {
	TotalCommitted int64
	Unresolved     int
	UnknownCharges int
	Counts         map[ChargeCategory]int
}

type chargeEntry struct {
	category   ChargeCategory
	ceiling    int64
	effective  int64
	reconciled bool
	unknown    bool
}

// RootLedger atomically reserves conservative capacity before dispatch,
// persists charge identities and ceilings to the journal, reconciles reliable
// usage, retains unknown charges, and reconstructs unresolved counters on
// restart.
type RootLedger struct {
	mu      sync.Mutex
	journal *Journal
	limits  LedgerLimits
	charges map[string]*chargeEntry
	counts  map[ChargeCategory]int
	total   int64
}

// NewRootLedger builds a RootLedger backed by j, replaying any previously
// persisted budget charges so restarts cannot reset unresolved counters.
func NewRootLedger(j *Journal, limits LedgerLimits) (*RootLedger, error) {
	if j == nil || limits.TotalCeiling <= 0 {
		return nil, errors.New("invalid root ledger configuration")
	}
	maxByCat := make(map[ChargeCategory]int, len(limits.MaxByCategory))
	for k, v := range limits.MaxByCategory {
		maxByCat[k] = v
	}
	l := &RootLedger{
		journal: j,
		limits: LedgerLimits{
			TotalCeiling:  limits.TotalCeiling,
			MaxByCategory: maxByCat,
		},
		charges: make(map[string]*chargeEntry),
		counts:  make(map[ChargeCategory]int),
	}
	j.mu.Lock()
	records := append([]Record(nil), j.ledgerRecords...)
	j.mu.Unlock()
	for _, r := range records {
		l.applyRecordLocked(r)
	}
	return l, nil
}

// Reserve atomically verifies total ceiling and category count bounds, then
// persists the conservative reservation to the journal before dispatch.
func (l *RootLedger) Reserve(chargeID string, category ChargeCategory, ceiling int64) error {
	if !ValidID(chargeID) || ceiling <= 0 {
		return errors.New("invalid budget reservation")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, exists := l.charges[chargeID]; exists {
		return errors.New("duplicate budget charge ID")
	}
	if maxCount, bounded := l.limits.MaxByCategory[category]; bounded && l.counts[category] >= maxCount {
		return ErrQuotaExceeded
	}
	if l.total+ceiling > l.limits.TotalCeiling {
		return ErrQuotaExceeded
	}
	l.journal.mu.Lock()
	r, err := l.journal.appendLocked(Record{
		Kind:     KindBudgetCharge,
		Origin:   protocol.OriginLocal,
		ChargeID: chargeID,
		Category: category,
		Ceiling:  ceiling,
	})
	l.journal.mu.Unlock()
	if err != nil {
		return err
	}
	l.applyRecordLocked(r)
	return nil
}

// Reconcile updates a reserved charge after a response completes. When known
// is false, the conservative ceiling is retained rather than released.
func (l *RootLedger) Reconcile(chargeID string, actual int64, known bool) error {
	if actual < 0 {
		return errors.New("negative actual usage")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.charges[chargeID]
	if !ok || entry.reconciled {
		return ErrStaleOperation
	}
	l.journal.mu.Lock()
	r, err := l.journal.appendLocked(Record{
		Kind:       KindBudgetCharge,
		Origin:     protocol.OriginLocal,
		ChargeID:   chargeID,
		Category:   entry.category,
		Ceiling:    entry.ceiling,
		Actual:     actual,
		KnownUsage: known,
		Reconciled: true,
	})
	l.journal.mu.Unlock()
	if err != nil {
		return err
	}
	l.applyRecordLocked(r)
	return nil
}

// Snapshot returns a detached summary of committed totals and counts.
func (l *RootLedger) Snapshot() LedgerSnapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	counts := make(map[ChargeCategory]int, len(l.counts))
	for k, v := range l.counts {
		counts[k] = v
	}
	snap := LedgerSnapshot{
		TotalCommitted: l.total,
		Counts:         counts,
	}
	for _, entry := range l.charges {
		if !entry.reconciled {
			snap.Unresolved++
		}
		if entry.unknown {
			snap.UnknownCharges++
		}
	}
	return snap
}

func (l *RootLedger) applyRecordLocked(r Record) {
	if !r.Reconciled {
		if _, exists := l.charges[r.ChargeID]; exists {
			return
		}
		l.charges[r.ChargeID] = &chargeEntry{
			category:  r.Category,
			ceiling:   r.Ceiling,
			effective: r.Ceiling,
		}
		l.counts[r.Category]++
		l.total += r.Ceiling
		return
	}
	entry, ok := l.charges[r.ChargeID]
	if !ok || entry.reconciled {
		return
	}
	entry.reconciled = true
	if r.KnownUsage {
		l.total = l.total - entry.effective + r.Actual
		entry.effective = r.Actual
	} else {
		// Retain conservative ceiling when usage is unknown.
		entry.unknown = true
	}
}

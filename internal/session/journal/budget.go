package journal

import (
	"errors"
	"fmt"
	"math"
)

var ErrBudgetLimitExceeded = errors.New("journal token budget limit exceeded")

type budgetCharge struct {
	reserved int64
	used     int64
	settled  bool
}

type budgetLedger struct {
	charges map[string]budgetCharge
	total   int64
	limit   int64
}

// CreateBudget opens a new journal for one shared token budget.
func CreateBudget(path string, limit int64) (*Journal, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("budget limit must be positive")
	}
	j, err := Create(path)
	if err != nil {
		return nil, err
	}
	if err := j.Append(Record{
		FormatVersion: 2, RecordID: "budget-limit", Kind: KindBudgetLimit,
		TokenLimit: limit,
	}); err != nil {
		return nil, errors.Join(err, j.Close())
	}
	return j, nil
}

// OpenBudget restores the saved limit and charges for a shared token budget.
func OpenBudget(path string) (*Journal, error) {
	j, err := Open(path)
	if err != nil {
		return nil, err
	}
	if j.budget.limit == 0 {
		return nil, errors.Join(errors.New("journal has no saved budget limit"), j.Close())
	}
	return j, nil
}

func (l *budgetLedger) check(b Budget) error {
	charge, exists := l.charges[b.ChargeID]
	if b.UsedTokens == nil {
		if exists {
			return fmt.Errorf("budget charge %q already reserved", b.ChargeID)
		}
		if l.limit != 0 && b.ReservedTokens > l.limit-l.total {
			return fmt.Errorf("%w: counted %d, requested %d, limit %d", ErrBudgetLimitExceeded, l.total, b.ReservedTokens, l.limit)
		}
		if b.ReservedTokens > math.MaxInt64-l.total {
			return fmt.Errorf("budget total would overflow")
		}
		return nil
	}
	if !exists {
		return fmt.Errorf("budget charge %q has no reservation", b.ChargeID)
	}
	if charge.settled {
		return fmt.Errorf("budget charge %q already settled", b.ChargeID)
	}
	if *b.UsedTokens > math.MaxInt64-(l.total-charge.reserved) {
		return fmt.Errorf("budget total would overflow")
	}
	return nil
}

func (l *budgetLedger) apply(b Budget) {
	if b.UsedTokens == nil {
		l.charges[b.ChargeID] = budgetCharge{reserved: b.ReservedTokens}
		l.total += b.ReservedTokens
		return
	}
	charge := l.charges[b.ChargeID]
	charge.used, charge.settled = *b.UsedTokens, true
	l.charges[b.ChargeID] = charge
	l.total = l.total - charge.reserved + charge.used
}

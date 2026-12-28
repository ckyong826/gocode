package journal

import (
	"errors"
	"fmt"
	"math"
)

var ErrBudgetLimitExceeded = errors.New("journal token budget limit exceeded")

type BudgetCategory string

const (
	BudgetOrdinary     BudgetCategory = "ordinary"
	BudgetNative       BudgetCategory = "native"
	BudgetSummary      BudgetCategory = "summary"
	BudgetVerification BudgetCategory = "verification"
	BudgetRetry        BudgetCategory = "retry"
	BudgetHandover     BudgetCategory = "handover"
)

func (c BudgetCategory) valid() bool {
	switch c {
	case BudgetOrdinary, BudgetNative, BudgetSummary, BudgetVerification, BudgetRetry, BudgetHandover:
		return true
	}
	return false
}

func (b Budget) category() BudgetCategory {
	if b.Category == "" {
		return BudgetOrdinary
	}
	return b.Category
}

type budgetCharge struct {
	reserved int64
	used     int64
	settled  bool
	scope    RecordScope
	category BudgetCategory
}

type budgetLedger struct {
	charges    map[string]budgetCharge
	total      int64
	limit      int64
	callLimits map[BudgetCategory]int
	counts     map[BudgetCategory]int
}

// CreateBudget opens a new journal for one shared token budget.
func CreateBudget(path string, limit int64) (*Journal, error) {
	return CreateBudgetWithLimits(path, limit, nil)
}

func CreateBudgetWithLimits(path string, limit int64, counts map[BudgetCategory]int) (*Journal, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("budget limit must be positive")
	}
	for category, maxCalls := range counts {
		if !category.valid() || maxCalls <= 0 {
			return nil, fmt.Errorf("invalid budget call limit")
		}
	}
	j, err := Create(path)
	if err != nil {
		return nil, err
	}
	if err := j.Append(Record{
		FormatVersion: 2, RecordID: "budget-limit", Kind: KindBudgetLimit,
		TokenLimit: limit, CallLimits: counts,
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

func (l *budgetLedger) check(b Budget, scope RecordScope) error {
	charge, exists := l.charges[b.ChargeID]
	if b.UsedTokens == nil {
		if exists {
			return fmt.Errorf("budget charge %q already reserved", b.ChargeID)
		}
		if l.limit != 0 && b.ReservedTokens > l.limit-l.total {
			return fmt.Errorf("%w: counted %d, requested %d, limit %d", ErrBudgetLimitExceeded, l.total, b.ReservedTokens, l.limit)
		}
		category := b.category()
		if limit := l.callLimits[category]; limit > 0 && l.counts[category] >= limit {
			return fmt.Errorf("%w: %s call limit %d", ErrBudgetLimitExceeded, category, limit)
		}
		if b.ReservedTokens > math.MaxInt64-l.total {
			return fmt.Errorf("budget total would overflow")
		}
		return nil
	}
	if !exists {
		return fmt.Errorf("budget charge %q has no reservation", b.ChargeID)
	}
	if scope != charge.scope || b.Category != "" && b.Category != charge.category {
		return fmt.Errorf("budget charge scope or category mismatch")
	}
	if charge.settled {
		return fmt.Errorf("budget charge %q already settled", b.ChargeID)
	}
	if *b.UsedTokens > math.MaxInt64-(l.total-charge.reserved) {
		return fmt.Errorf("budget total would overflow")
	}
	return nil
}

func (l *budgetLedger) apply(b Budget, scope RecordScope) {
	if b.UsedTokens == nil {
		category := b.category()
		l.charges[b.ChargeID] = budgetCharge{reserved: b.ReservedTokens, category: category, scope: scope}
		l.counts[category]++
		l.total += b.ReservedTokens
		return
	}
	charge := l.charges[b.ChargeID]
	charge.used, charge.settled = *b.UsedTokens, true
	l.charges[b.ChargeID] = charge
	l.total = l.total - charge.reserved + charge.used
}

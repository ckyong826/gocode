package journal

import (
	"errors"
	"math"
	"path/filepath"
	"testing"
)

func TestSharedBudgetJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "root-budget.jsonl")
	j, err := CreateBudget(path, 400)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()

	type reservation struct {
		agent string
		err   error
	}
	results := make(chan reservation, 2)
	for _, agent := range []string{"agent-a", "agent-b"} {
		go func() {
			results <- reservation{agent, j.Append(Record{
				FormatVersion: 2, RecordID: "reserve-" + agent, SessionID: "s1",
				TaskID: "root", AgentID: agent, Kind: KindBudget,
				Budget: &Budget{ChargeID: agent, ReservedTokens: 300},
			})}
		}()
	}
	var winner string
	for range 2 {
		r := <-results
		if r.err == nil {
			if winner != "" {
				t.Fatal("both agents reserved the same remaining tokens")
			}
			winner = r.agent
		} else if !errors.Is(r.err, ErrBudgetLimitExceeded) {
			t.Fatalf("reservation for %s: %v", r.agent, r.err)
		}
	}
	if winner == "" {
		t.Fatal("neither agent could reserve tokens")
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenBudget(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if reopened.budget.limit != 400 || reopened.budget.total != 300 {
		t.Fatalf("restored budget limit=%d total=%d, want 400 and 300", reopened.budget.limit, reopened.budget.total)
	}
	next := Record{
		FormatVersion: 2, RecordID: "another-reservation", SessionID: "s1", TaskID: "root",
		AgentID: "agent-c", Kind: KindBudget, Budget: &Budget{ChargeID: "call-c", ReservedTokens: 101},
	}
	if err := reopened.Append(next); !errors.Is(err, ErrBudgetLimitExceeded) {
		t.Fatalf("reservation after restart = %v, want budget limit error", err)
	}

	used := int64(450)
	if err := reopened.Append(Record{
		FormatVersion: 2, RecordID: "settle", SessionID: "s1", TaskID: "root",
		AgentID: winner, Kind: KindBudget, Budget: &Budget{ChargeID: winner, UsedTokens: &used},
	}); err != nil {
		t.Fatalf("save actual usage above limit: %v", err)
	}
	next.Budget.ReservedTokens = 1
	if err := reopened.Append(next); !errors.Is(err, ErrBudgetLimitExceeded) {
		t.Fatalf("reservation after overage = %v, want budget limit error", err)
	}
	if reopened.budget.total != used {
		t.Fatalf("total after overage = %d, want %d", reopened.budget.total, used)
	}
}

func TestBudgetCategoryCountSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.jsonl")
	j, err := CreateBudgetWithLimits(path, 1000, map[BudgetCategory]int{BudgetSummary: 1})
	if err != nil {
		t.Fatal(err)
	}
	r := Record{FormatVersion: 2, RecordID: "reserve", SessionID: "s", TaskID: "t",
		AgentID: "a", Kind: KindBudget, Budget: &Budget{ChargeID: "c", Category: BudgetSummary, ReservedTokens: 100}}
	if err := j.Append(r); err != nil {
		j.Close()
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenBudget(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	r.RecordID, r.Budget.ChargeID = "next", "next"
	if err := reopened.Append(r); !errors.Is(err, ErrBudgetLimitExceeded) {
		t.Fatalf("second summary reservation = %v, want category limit error", err)
	}
	r.Budget.Category = BudgetVerification
	if err := reopened.Append(r); err != nil {
		t.Fatalf("independent verification reservation: %v", err)
	}
}

func TestJournalReopensBudgetRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	r := Record{
		FormatVersion: 2, RecordID: "reserve", SessionID: "s1",
		TaskID: "t1", AgentID: "a1", Kind: KindBudget,
	}
	zero, negative := int64(0), int64(-1)
	for _, invalid := range []*Budget{
		nil,
		{ReservedTokens: 1000},
		{ChargeID: "call-1"},
		{ChargeID: "call-1", ReservedTokens: 1000, UsedTokens: &zero},
		{ChargeID: "call-1", UsedTokens: &negative},
	} {
		r.Budget = invalid
		if err := j.Append(r); err == nil {
			t.Fatalf("invalid budget accepted: %+v", invalid)
		}
	}
	r.Budget = &Budget{ChargeID: "call-1", ReservedTokens: 1000}
	if err := j.Append(r); err != nil {
		t.Fatal(err)
	}
	r.RecordID, r.Budget = "usage", &Budget{ChargeID: "call-1", UsedTokens: &zero}
	if err := j.Append(r); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	reserve, err := reopened.lookupRecord("reserve")
	if err != nil || reserve.Budget == nil || reserve.Budget.ReservedTokens != 1000 || reserve.Budget.UsedTokens != nil {
		t.Fatalf("reservation = %+v, %v, want 1000 reserved with no usage", reserve.Budget, err)
	}
	usage, err := reopened.lookupRecord("usage")
	if err != nil || usage.Budget == nil || usage.Budget.ChargeID != reserve.Budget.ChargeID ||
		usage.Budget.UsedTokens == nil || *usage.Budget.UsedTokens != 0 {
		t.Fatalf("usage = %+v, %v, want zero usage for the same charge", usage.Budget, err)
	}
}

func TestJournalReconcilesBudgetAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.jsonl")
	j, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	r := Record{
		FormatVersion: 2, SessionID: "s1", TaskID: "t1", AgentID: "a1", Kind: KindBudget,
	}
	for _, b := range []Budget{
		{ChargeID: "call-1", ReservedTokens: 1000},
		{ChargeID: "call-2", ReservedTokens: 200},
	} {
		r.RecordID, r.Budget = b.ChargeID+"-reserve", &b
		if err := j.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if total := reopened.budget.total; total != 1200 {
		t.Fatalf("total after reopening = %d, want 1200 still reserved", total)
	}

	used := int64(600)
	r.RecordID, r.Budget = "usage", &Budget{ChargeID: "call-1", UsedTokens: &used}
	if err := reopened.Append(r); err != nil {
		t.Fatal(err)
	}
	if total := reopened.budget.total; total != 800 {
		t.Fatalf("total after settlement = %d, want 800", total)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	settled, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer settled.Close()

	for _, invalid := range []Budget{
		{ChargeID: "call-1", UsedTokens: &used},
		{ChargeID: "call-1", ReservedTokens: 1000},
		{ChargeID: "unreserved", UsedTokens: &used},
		{ChargeID: "overflow", ReservedTokens: math.MaxInt64},
	} {
		r.RecordID, r.Budget = "rejected", &invalid
		if err := settled.Append(r); err == nil {
			t.Fatalf("invalid budget transition accepted: %+v", invalid)
		}
	}
	if settled.budget.total != 800 || settled.lastSequence != 3 {
		t.Fatalf("total=%d sequence=%d after rejected transitions, want 800 and 3", settled.budget.total, settled.lastSequence)
	}
}

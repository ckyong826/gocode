package evaluation

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/ckyong826/gocode/evals/fixtures"
)

func TestE110_RunnerPreservesEveryAttempt(t *testing.T) {
	f := fixture(t, "E02")
	n := 0
	run := func(ctx context.Context, task Task) (Candidate, error) {
		n++
		if task.Workspace["sum.go"] != f.Workspace["sum.go"] {
			t.Fatal("attempt reused modified workspace")
		}
		switch n {
		case 1:
			maps.Copy(task.Workspace, f.Reference)
			return Candidate{Files: task.Workspace, Metrics: Metrics{ToolCalls: 2}}, nil
		case 2:
			return Candidate{}, errors.New("provider failure")
		default:
			return Candidate{Files: task.Workspace, Status: TimedOut}, nil
		}
	}
	check := func(context.Context, map[string]string, string) (CheckResult, error) {
		return CheckResult{Passed: true}, nil
	}
	report, err := Run(context.Background(), snapshotForTest(t, f), Options{Repeats: 3, Timeout: time.Second, ToolLimit: 30}, run, check)
	if err != nil || len(report.Attempts) != 3 || report.Attempts[0].Status != Passed ||
		report.Attempts[1].Status != InfrastructureFailed || report.Attempts[2].Status != TimedOut {
		t.Fatalf("lost attempt: %#v %v", report, err)
	}
}

func TestE111_RunnerBudgetAndPolicy(t *testing.T) {
	f := fixture(t, "E01")
	run := func(context.Context, Task) (Candidate, error) {
		return Candidate{Metrics: Metrics{ToolCalls: 31}}, nil
	}
	report, err := Run(context.Background(), snapshotForTest(t, f), Options{Repeats: 1, Timeout: time.Second, ToolLimit: 30}, run, nil)
	if err != nil || report.Attempts[0].Status != PolicyViolation {
		t.Fatal("tool budget not enforced")
	}
}

func TestE114_CandidateCannotAssignItsOwnGrade(t *testing.T) {
	f := fixture(t, "E02")
	run := func(context.Context, Task) (Candidate, error) {
		return Candidate{Files: maps.Clone(f.Workspace), Status: Passed}, nil
	}
	report, err := Run(context.Background(), snapshotForTest(t, f), Options{Repeats: 1, Timeout: time.Second, ToolLimit: 30}, run, nil)
	if err != nil || report.Attempts[0].Status != InfrastructureFailed {
		t.Fatal("candidate assigned its own passing grade")
	}
}

func snapshotForTest(t *testing.T, f fixtures.Case) fixtures.Snapshot {
	t.Helper()
	dataset, err := fixtures.NewSnapshot([]fixtures.Case{f})
	if err != nil {
		t.Fatal(err)
	}
	return dataset
}

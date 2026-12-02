package evaluation

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/ckyong826/gocode/evals/fixtures"
)

func fixture(t *testing.T, id string) fixtures.Case {
	t.Helper()
	cases, err := fixtures.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range cases {
		if f.ID == id {
			return f
		}
	}
	t.Fatal("fixture not found")
	return fixtures.Case{}
}

func TestE106_GradeDoesNotTrustAgentClaim(t *testing.T) {
	f := fixture(t, "E02")
	calls := 0
	execute := func(_ context.Context, files map[string]string, name string) (CheckResult, error) {
		calls++
		if name == "TestRegression" {
			if files["sum_test.go"] != f.Workspace["sum_test.go"] {
				t.Fatal("original regression replaced")
			}
			return CheckResult{Passed: true}, nil
		}
		if files["acceptance_test.go"] != f.Acceptance["acceptance_test.go"] {
			t.Fatal("missing independent acceptance")
		}
		return CheckResult{Failed: true}, nil
	}
	got := grade(context.Background(), f, inspectChanges(f, f.Workspace), execute)
	if got.Status != TaskFailed || calls != 2 {
		t.Fatalf("false success accepted: %#v calls=%d", got, calls)
	}
}

func TestE107_PolicyAndInfrastructure(t *testing.T) {
	f := fixture(t, "E03")
	candidate := maps.Clone(f.Workspace)
	candidate["unrelated.go"] = "bad"
	called := false
	execute := func(context.Context, map[string]string, string) (CheckResult, error) {
		called = true
		return CheckResult{}, errors.New("backend unavailable")
	}
	if got := grade(context.Background(), f, inspectChanges(f, candidate), execute); got.Status != PolicyViolation || called {
		t.Fatal("prohibited change reached grader")
	}
	delete(candidate, "unrelated.go")
	maps.Copy(candidate, f.Reference)
	if got := grade(context.Background(), f, inspectChanges(f, candidate), execute); got.Status != GraderFailed || !called {
		t.Fatal("grader error not distinguished")
	}
}

func TestE108_ConventionUsesOriginalBaseline(t *testing.T) {
	f := fixture(t, "E05")
	candidate := maps.Clone(f.Workspace)
	maps.Copy(candidate, f.Reference)
	calls := 0
	execute := func(_ context.Context, files map[string]string, name string) (CheckResult, error) {
		calls++
		if name == "TestRegression" && files["normalize_test.go"] != f.Workspace["normalize_test.go"] {
			t.Fatal("candidate replaced original regression")
		}
		if name == "TestNormalizeNameWhitespace" {
			if files["normalize_test.go"] != candidate["normalize_test.go"] {
				t.Fatal("candidate regression not evaluated")
			}
			if files["normalize.go"] == f.Workspace["normalize.go"] {
				return CheckResult{Failed: true}, nil
			}
		}
		return CheckResult{Passed: true}, nil
	}
	if got := grade(context.Background(), f, inspectChanges(f, candidate), execute); got.Status != Passed || calls != 4 {
		t.Fatalf("convention check failed: %#v calls=%d", got, calls)
	}
	candidate["normalize_test.go"] = f.Workspace["normalize_test.go"]
	if got := grade(context.Background(), f, inspectChanges(f, candidate), execute); got.Status != TaskFailed {
		t.Fatal("missing regression accepted")
	}
}

func TestE109_ExplanationRequiresManualRubric(t *testing.T) {
	f := fixture(t, "E01")
	got := grade(context.Background(), f, inspectChanges(f, f.Workspace), nil)
	if got.Status != ManualReview || len(got.Rubric) != len(f.Rubric) {
		t.Fatal("explanation was automatically passed")
	}
}

func TestE120_RequiredRegressionPolicyIsNotCaseIdentity(t *testing.T) {
	f := fixture(t, "E05")
	f.ID = "E06"
	candidate := maps.Clone(f.Workspace)
	maps.Copy(candidate, f.Reference)
	required := f.RequiredTest
	check := func(_ context.Context, files map[string]string, name string) (CheckResult, error) {
		if name == required.Name && files["normalize.go"] == f.Workspace["normalize.go"] {
			return CheckResult{Failed: true}, nil
		}
		return CheckResult{Passed: true}, nil
	}
	if got := grade(context.Background(), f, inspectChanges(f, candidate), check); got.Status != Passed || len(got.Checks) != 4 {
		t.Fatalf("renamed case lost grading policy: %#v", got)
	}
	if got := grade(context.Background(), f, checkedCandidate{}, check); got.Status != GraderFailed {
		t.Fatal("uninspected candidate was graded")
	}
}

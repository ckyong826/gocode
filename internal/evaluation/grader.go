package evaluation

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"strings"

	"github.com/ckyong826/gocode/evals/fixtures"
)

type Status string

const (
	Passed               Status = "passed"
	TaskFailed           Status = "task_failed"
	PolicyViolation      Status = "policy_violation"
	InfrastructureFailed Status = "infrastructure_failed"
	GraderFailed         Status = "grader_failed"
	TimedOut             Status = "timed_out"
	ManualReview         Status = "manual_review"
	Cancelled            Status = "cancelled"
	BudgetExhausted      Status = "budget_exhausted"
)

// CheckResult refers to a named test actually observed by the backend.
// A successful process exit without that test passing is not a pass.
type CheckResult struct {
	Passed bool
	Failed bool
}

// CheckExecutor must use a fresh isolated workspace for every invocation.
// It must distinguish candidate test failure from infrastructure errors.
type CheckExecutor func(context.Context, map[string]string, string) (CheckResult, error)

type Check struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
}

type Grade struct {
	Status     Status     `json:"status"`
	Inspection Inspection `json:"inspection"`
	Checks     []Check    `json:"checks"`
	Rubric     []string   `json:"rubric,omitempty"`
}

func grade(ctx context.Context, f fixtures.Case, inspected checkedCandidate, execute CheckExecutor) Grade {
	g := Grade{Inspection: inspected.Inspection}
	if !inspected.checked {
		g.Status = GraderFailed
		return g
	}
	if len(g.Inspection.Violations) != 0 {
		g.Status = PolicyViolation
		return g
	}
	if f.Kind == fixtures.Explanation {
		g.Status, g.Rubric = ManualReview, append([]string(nil), f.Rubric...)
		return g
	}
	if execute == nil {
		g.Status = GraderFailed
		return g
	}
	source := maps.Clone(f.Workspace)
	for _, change := range g.Inspection.Changes {
		if !strings.HasSuffix(change.Path, "_test.go") {
			source[change.Path] = inspected.edits[change.Path]
		}
	}
	run := func(label string, files map[string]string, test string, expectFailure bool) bool {
		result, err := execute(ctx, maps.Clone(files), test)
		if err != nil || (result.Passed && result.Failed) {
			g.Status = GraderFailed
			return false
		}
		ok := result.Passed
		if expectFailure {
			ok = result.Failed
		}
		g.Checks = append(g.Checks, Check{Name: label, Passed: ok})
		if !ok {
			g.Status = TaskFailed
		}
		return ok
	}
	// Candidate test files cannot replace trusted regression assertions.
	regression := run("original_regression", source, "TestRegression", false)
	// A broken regression is still a task failure; evaluate acceptance too.
	if g.Status == GraderFailed {
		return g
	}
	acceptance := maps.Clone(source)
	maps.Copy(acceptance, f.Acceptance)
	accepted := run("independent_acceptance", acceptance, "TestAcceptance", false)
	if g.Status == GraderFailed || !regression || !accepted {
		return g
	}
	if required := f.RequiredTest; required != nil {
		name := required.Name
		test := inspected.edits[required.File]
		if !hasTest(test, name) {
			g.Checks = append(g.Checks, Check{Name: "required_test_exists"})
			g.Status = TaskFailed
			return g
		}
		broken := maps.Clone(f.Workspace)
		broken[required.File] = test
		fixed := maps.Clone(source)
		fixed[required.File] = test
		if !run("candidate_test_detects_original_bug", broken, name, true) ||
			!run("candidate_test_passes_fix", fixed, name, false) {
			return g
		}
	}
	g.Status = Passed
	return g
}

func hasTest(source, name string) bool {
	f, err := parser.ParseFile(token.NewFileSet(), "candidate_test.go", source, 0)
	if err != nil {
		return false
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Recv == nil && fn.Name.Name == name && fn.Body != nil {
			return true
		}
	}
	return false
}

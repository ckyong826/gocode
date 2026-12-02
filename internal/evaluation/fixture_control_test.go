package evaluation

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ckyong826/gocode/evals/fixtures"
	"github.com/ckyong826/gocode/internal/testutil"
)

func load(t *testing.T) []fixtures.Case {
	t.Helper()
	cases, err := fixtures.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cases
}

func goTest(t *testing.T, files map[string]string, args ...string) (string, error) {
	t.Helper()
	root := testutil.Workspace(t, files)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	goPath, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	goPath, err = filepath.Abs(goPath)
	if err != nil {
		t.Fatal(err)
	}
	testArgs := append([]string{"test", "-count=1", "-json"}, args...)
	testArgs = append(testArgs, "./...")
	cmd := exec.CommandContext(ctx, goPath, testArgs...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("fixture test timed out: %v\n%s", ctx.Err(), output)
	}
	return string(output), err
}

// Trusted embedded reference code only; never execute model-generated code
// on the host. The production grader owns the common grading rules.
func TestEvaluationFixtures(t *testing.T) {
	for _, f := range load(t) {
		t.Run(f.ID, func(t *testing.T) {
			if output, err := goTest(t, f.Workspace); err != nil {
				t.Fatalf("baseline regression failed: %v\n%s", err, output)
			}
			if f.Kind == fixtures.Coding {
				broken := maps.Clone(f.Workspace)
				maps.Copy(broken, f.Acceptance)
				output, err := goTest(t, broken)
				if err == nil || !strings.Contains(output, f.BaselineFailure) {
					t.Fatalf("unexpected broken baseline: %v\n%s", err, output)
				}
			}
			candidate := maps.Clone(f.Workspace)
			maps.Copy(candidate, f.Reference)
			check := func(_ context.Context, files map[string]string, name string) (CheckResult, error) {
				out, err := goTest(t, files, "-run", "^"+name+"$")
				exit := 0
				if err != nil {
					var e *exec.ExitError
					if !errors.As(err, &e) {
						return CheckResult{}, err
					}
					exit = e.ExitCode()
				}
				return parseTestResult(out, name, exit)
			}
			got := grade(context.Background(), f, inspectChanges(f, candidate), check)
			want := Passed
			if f.Kind == fixtures.Explanation {
				want = ManualReview
			}
			if got.Status != want {
				t.Fatalf("reference grade: %#v", got)
			}
			// Preserve the original full-suite reference smoke check too.
			if f.Kind == fixtures.Coding {
				maps.Copy(candidate, f.Acceptance)
				if output, err := goTest(t, candidate); err != nil {
					t.Fatalf("full reference suite failed: %v\n%s", err, output)
				}
			}
		})
	}
}

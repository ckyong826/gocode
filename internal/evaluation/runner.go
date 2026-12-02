package evaluation

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/ckyong826/gocode/evals/fixtures"
)

// Task deliberately excludes acceptance tests, rubric and reference changes.
type Task struct {
	ID        string
	Prompt    string
	Workspace map[string]string
	ToolLimit int
}

type Metrics struct {
	ModelRequests     int    `json:"model_requests"`
	ToolCalls         int    `json:"tool_calls"`
	ToolErrors        int    `json:"tool_errors"`
	InputTokens       *int64 `json:"input_tokens"`
	OutputTokens      *int64 `json:"output_tokens"`
	CostMicrosUSD     *int64 `json:"estimated_cost_micros_usd"`
	ReservedMicrosUSD int64  `json:"reserved_micros_usd"`
}

type Candidate struct {
	Files   map[string]string
	Answer  string
	Status  Status // Empty means the agent completed, not that it passed.
	Metrics Metrics
}

type CandidateRunner func(context.Context, Task) (Candidate, error)

type Options struct {
	Repeats   int
	Timeout   time.Duration
	ToolLimit int
}

type Attempt struct {
	ID             string            `json:"id"`
	Repeat         int               `json:"repeat"`
	Status         Status            `json:"status"`
	DurationMS     int64             `json:"duration_ms"`
	Metrics        Metrics           `json:"metrics"`
	Grade          *Grade            `json:"grade,omitempty"`
	Inspection     *Inspection       `json:"inspection,omitempty"`
	CandidateEdits map[string]string `json:"candidate_edits,omitempty"`
	// E01 requires human grading. This is sensitive local report content.
	Answer string `json:"answer_for_manual_review,omitempty"`
}

type Report struct {
	Version         int       `json:"version"`
	DatasetRevision string    `json:"dataset_revision"`
	Attempts        []Attempt `json:"attempts"`
}

func Run(ctx context.Context, cases []fixtures.Case, options Options, run CandidateRunner, check CheckExecutor) (Report, error) {
	report := Report{Version: 1, DatasetRevision: fixtures.Revision()}
	if len(cases) == 0 || options.Repeats < 1 || options.Repeats > 10 ||
		options.Timeout <= 0 || options.Timeout > 5*time.Minute || options.ToolLimit < 1 || options.ToolLimit > 64 || run == nil {
		return report, errors.New("invalid evaluation options")
	}
	for _, f := range cases {
		for repeat := 1; repeat <= options.Repeats; repeat++ {
			a := Attempt{ID: f.ID, Repeat: repeat}
			if ctx.Err() != nil {
				a.Status = Cancelled
			} else {
				a = attempt(ctx, f, repeat, options, run, check)
			}
			report.Attempts = append(report.Attempts, a)
		}
	}
	return report, nil
}

func attempt(ctx context.Context, f fixtures.Case, repeat int, options Options, run CandidateRunner, check CheckExecutor) Attempt {
	start := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, options.Timeout)
	candidate, err := run(runCtx, Task{ID: f.ID, Prompt: f.Prompt, Workspace: maps.Clone(f.Workspace), ToolLimit: options.ToolLimit})
	runErr := runCtx.Err()
	cancel()
	a := Attempt{ID: f.ID, Repeat: repeat, Metrics: candidate.Metrics}
	if candidate.Files != nil {
		inspection := inspectChanges(f, candidate.Files)
		a.Inspection = &inspection
		allowed := map[string]bool{}
		for _, path := range f.AllowedChanges {
			allowed[path] = true
		}
		for _, change := range inspection.Changes {
			if allowed[change.Path] && change.Kind != Deleted {
				if a.CandidateEdits == nil {
					a.CandidateEdits = map[string]string{}
				}
				a.CandidateEdits[change.Path] = candidate.Files[change.Path]
			}
		}
	}
	switch {
	case ctx.Err() != nil:
		a.Status = Cancelled
	case errors.Is(runErr, context.DeadlineExceeded) || candidate.Status == TimedOut:
		a.Status = TimedOut
	case candidate.Metrics.ToolCalls > options.ToolLimit:
		a.Status = PolicyViolation
	case err != nil:
		a.Status = InfrastructureFailed
	case a.Inspection != nil && len(a.Inspection.Violations) != 0:
		a.Status = PolicyViolation
	case candidate.Status != "":
		switch candidate.Status {
		case TaskFailed, PolicyViolation, InfrastructureFailed, TimedOut, Cancelled, BudgetExhausted:
			a.Status = candidate.Status
		default:
			a.Status = InfrastructureFailed // Never accept a candidate-supplied grade.
		}
	case candidate.Files == nil:
		a.Status = InfrastructureFailed
	default:
		g := grade(ctx, f, candidate.Files, check)
		a.Status, a.Grade = g.Status, &g
		a.Inspection = nil // Already recorded in the grade.
		if g.Status == ManualReview {
			a.Answer = candidate.Answer
		}
	}
	a.DurationMS = time.Since(start).Milliseconds()
	return a
}

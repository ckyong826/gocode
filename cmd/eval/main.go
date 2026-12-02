// Command eval runs the small Phase 1 smoke suite. It never runs paid requests
// unless explicitly invoked with --live and a spending reservation.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/ckyong826/gocode/evals/fixtures"
	"github.com/ckyong826/gocode/internal/evaluation"
	"github.com/ckyong826/gocode/internal/provider/openai"
)

type runConfiguration struct {
	Kind                  string `json:"kind"`
	HarnessRevision       string `json:"harness_revision"`
	SourceDatasetRevision string `json:"source_dataset_revision"`
	BinarySHA256          string `json:"binary_sha256"`
	GoVersion             string `json:"go_version"`
	Platform              string `json:"platform"`
	ImageID               string `json:"image_id"`
	Provider              string `json:"provider,omitempty"`
	Model                 string `json:"model,omitempty"`
	evaluation.Options
	ModelTurns           int   `json:"model_turn_limit"`
	ShellTimeoutSeconds  int   `json:"shell_timeout_seconds"`
	GraderTimeoutSeconds int   `json:"grader_timeout_seconds"`
	MaxOutputTokens      int   `json:"max_output_tokens,omitempty"`
	BudgetMicros         int64 `json:"budget_micros_usd"`
	RequestMicros        int64 `json:"request_reservation_micros_usd"`
	InputPrice           int64 `json:"input_price_micros_per_million"`
	OutputPrice          int64 `json:"output_price_micros_per_million"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := execute(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "eval:", err)
		os.Exit(1)
	}
}

func execute(ctx context.Context, args []string, out io.Writer) (err error) {
	flags := flag.NewFlagSet("eval", flag.ContinueOnError)
	flags.SetOutput(out)
	live := flags.Bool("live", false, "explicitly permit real model requests")
	control := flags.Bool("reference-control", false, "grade known reference fixes, not agent performance")
	task := flags.String("task", "all", "all or a case ID")
	reportPath := flags.String("out", "", "new local JSON report path (required)")
	cfg := runConfiguration{Options: evaluation.DefaultOptions(), ModelTurns: evaluation.ModelTurnLimit,
		ShellTimeoutSeconds: int(evaluation.ShellTimeout.Seconds()), GraderTimeoutSeconds: int(evaluation.GraderTimeout.Seconds()),
		GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH}
	flags.StringVar(&cfg.ImageID, "image", "", "trusted, locally available immutable Docker image ID")
	flags.StringVar(&cfg.Provider, "provider", "deepseek", "openai or deepseek")
	flags.StringVar(&cfg.Model, "model", "", "explicit model ID for live execution")
	flags.IntVar(&cfg.Repeats, "repeat", cfg.Repeats, "attempts per selected task")
	flags.IntVar(&cfg.TimeoutSeconds, "timeout", cfg.TimeoutSeconds, "candidate runtime seconds")
	flags.IntVar(&cfg.ToolLimit, "tools", cfg.ToolLimit, "tool-call limit")
	flags.IntVar(&cfg.MaxOutputTokens, "max-output-tokens", evaluation.DefaultOutputTokens, "provider completion token cap")
	flags.Int64Var(&cfg.BudgetMicros, "budget-micros", 0, "total permitted request reservations in micro USD")
	flags.Int64Var(&cfg.RequestMicros, "request-reservation-micros", 0, "conservative worst-case charge per request in micro USD")
	flags.Int64Var(&cfg.InputPrice, "input-price-micros-per-million", 0, "optional input token price")
	flags.Int64Var(&cfg.OutputPrice, "output-price-micros-per-million", 0, "optional output token price")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if *live == *control || flags.NArg() != 0 || *reportPath == "" ||
		cfg.Options.Validate() != nil {
		return errors.New("choose exactly one execution mode and valid limits; --out is required")
	}
	if *live && (cfg.Model == "" || cfg.BudgetMicros <= 0 || cfg.RequestMicros <= 0 ||
		cfg.RequestMicros > cfg.BudgetMicros || cfg.MaxOutputTokens < 1 || cfg.MaxOutputTokens > 32768) {
		return errors.New("live mode requires model, output cap and explicit positive spending reservations")
	}
	if cfg.InputPrice < 0 || cfg.OutputPrice < 0 || (cfg.InputPrice == 0) != (cfg.OutputPrice == 0) {
		return errors.New("provide both positive token prices or neither")
	}
	cfg.HarnessRevision = "unknown"
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				cfg.HarnessRevision = setting.Value
			}
			if *live && setting.Key == "vcs.modified" && setting.Value == "true" {
				return errors.New("live evaluation requires a clean harness revision")
			}
		}
	}
	if *live && cfg.HarnessRevision == "unknown" {
		return errors.New("build live evaluator from a clean Git checkout with VCS metadata")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	f, err := os.Open(exe)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, hashErr := io.Copy(h, f)
	if err := errors.Join(hashErr, f.Close()); err != nil {
		return err
	}
	cfg.BinarySHA256 = hex.EncodeToString(h.Sum(nil))
	cases, err := fixtures.Load()
	if err != nil {
		return err
	}
	sourceDataset, err := fixtures.NewSnapshot(cases)
	if err != nil {
		return err
	}
	cfg.SourceDatasetRevision = sourceDataset.Revision()
	if *task != "all" {
		var selected []fixtures.Case
		for _, f := range cases {
			if f.ID == *task {
				selected = append(selected, f)
			}
		}
		if len(selected) == 0 {
			return errors.New("unknown task")
		}
		cases = selected
	}
	dataset, err := fixtures.NewSnapshot(cases)
	if err != nil {
		return err
	}
	d, err := evaluation.NewDocker(cfg.ImageID)
	if err != nil {
		return err
	}
	if err := d.Probe(ctx); err != nil {
		return err
	}
	var runner evaluation.CandidateRunner
	if *live {
		cfg.Kind = "live_agent"
		var key string
		switch cfg.Provider {
		case "openai":
			key = os.Getenv("OPENAI_API_KEY")
		case "deepseek":
			key = os.Getenv("DEEPSEEK_API_KEY")
		default:
			return errors.New("unsupported provider")
		}
		p, err := openai.New(openai.Config{Dialect: openai.Dialect(cfg.Provider), Model: cfg.Model, APIKey: key, MaxCompletionTokens: cfg.MaxOutputTokens})
		if err != nil {
			return err
		}
		gate := &evaluation.SpendGate{Provider: p, CapMicros: cfg.BudgetMicros, PerRequestMicros: cfg.RequestMicros,
			InputPriceMicrosPerMillion: cfg.InputPrice, OutputPriceMicrosPerMillion: cfg.OutputPrice}
		runner = d.CandidateRunner(gate)
	} else {
		cfg.Kind, cfg.Provider, cfg.Model = "reference_control", "", ""
		cfg.MaxOutputTokens, cfg.BudgetMicros, cfg.RequestMicros, cfg.InputPrice, cfg.OutputPrice = 0, 0, 0, 0, 0
		byID := make(map[string]fixtures.Case)
		for _, f := range cases {
			byID[f.ID] = f
		}
		runner = func(_ context.Context, task evaluation.Task) (evaluation.Candidate, error) {
			maps.Copy(task.Workspace, byID[task.ID].Reference)
			return evaluation.Candidate{Files: task.Workspace}, nil
		}
	}
	reportFile, err := os.OpenFile(*reportPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("cannot create new report file")
	}
	defer func() { err = errors.Join(err, reportFile.Close()) }()
	report, err := evaluation.Run(ctx, dataset, cfg.Options, runner, d.Check)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(reportFile)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(struct {
		Configuration runConfiguration `json:"configuration"`
		evaluation.Report
	}{cfg, report}); err != nil {
		return err
	}
	if err := reportFile.Sync(); err != nil {
		return err
	}
	counts := map[evaluation.Status]int{}
	for _, a := range report.Attempts {
		counts[a.Status]++
		fmt.Fprintf(out, "%s attempt %d: %s\n", a.ID, a.Repeat, a.Status)
	}
	fmt.Fprintf(out, "%s: %d/%d passed, %d awaiting manual rubric\n", strings.ReplaceAll(cfg.Kind, "_", " "), counts[evaluation.Passed], len(report.Attempts), counts[evaluation.ManualReview])
	fmt.Fprintln(out, "Report saved; includes candidate edits and E01 answer. Treat as private.")
	if *control && counts[evaluation.Passed]+counts[evaluation.ManualReview] != len(report.Attempts) {
		return errors.New("reference control did not achieve expected grades")
	}
	return nil
}

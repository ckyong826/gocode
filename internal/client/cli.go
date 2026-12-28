// Package client composes the agent with a local command-line interface.
package client

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
	sessionstore "github.com/ckyong826/gocode/internal/session"
	"github.com/ckyong826/gocode/internal/session/journal"
	"github.com/ckyong826/gocode/internal/tool"
)

// RunCLI selects a one-shot prompt or an interactive terminal session.
func RunCLI(ctx context.Context, args []string, out, diagnostics io.Writer) int {
	return RunCLIWithStartupCheck(ctx, args, out, diagnostics, nil)
}

// RunCLIWithStartupCheck optionally runs a client-only notification check.
func RunCLIWithStartupCheck(ctx context.Context, args []string, out, diagnostics io.Writer, check func(context.Context, string) string) int {
	// An explicit provider logout is a recovery operation, even when the
	// saved settings are invalid.
	if len(args) == 2 && args[0] == "logout" {
		home, err := configHome(os.Getenv)
		if err == nil {
			err = logoutCredential(ctx, home, openai.Dialect(args[1]), nativeCredentialStore{home: home}, out)
		}
		if err != nil {
			fmt.Fprintln(diagnostics, "gocode:", terminalText(err.Error()))
			if ctx.Err() != nil {
				return 130
			}
			return 2
		}
		return 0
	}
	options := args
	command := ""
	if len(args) > 0 && configCommand(args[0]) {
		command = args[0]
		options = nil
	}
	cfg, err := readConfigOptions(options, os.Getenv, diagnostics)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(diagnostics, "gocode:", terminalText(err.Error()))
		return 2
	}
	store := nativeCredentialStore{home: cfg.home}
	if command != "" && command != "setup" {
		if err := manageConfig(ctx, args, out, diagnostics, cfg, store); err != nil {
			fmt.Fprintln(diagnostics, "gocode:", terminalText(err.Error()))
			if errors.Is(err, errSetupCancelled) || ctx.Err() != nil {
				return 130
			}
			return 2
		}
		return 0
	}
	if command == "setup" {
		if len(args) != 1 {
			fmt.Fprintln(diagnostics, "Usage: gocode setup")
			return 2
		}
		cfg, err = configureStartup(ctx, cfg, store, out)
	} else {
		resolved, resolveErr := completeConfig(cfg, "", os.Getenv, terminalCredentialLookup(ctx, out, store, cfg.prompt == ""))
		if resolveErr != nil && len(args) == 0 && interactiveTerminal(out) && !ciExecution(os.Getenv) {
			cfg, err = configureStartup(ctx, cfg, store, out)
		} else {
			cfg, err = resolved, resolveErr
		}
	}
	if err != nil {
		fmt.Fprintln(diagnostics, "gocode:", terminalText(err.Error()))
		if errors.Is(err, errSetupCancelled) || ctx.Err() != nil {
			return 130
		}
		return 2
	}
	cfg.startupCheck = check
	p, err := openai.New(cfg.modelProviderConfig())
	if err == nil {
		err = runClient(ctx, cfg, p, out, diagnostics)
	}
	if err != nil {
		fmt.Fprintln(diagnostics, "gocode:", terminalText(err.Error()))
		if errors.Is(ctx.Err(), context.Canceled) {
			return 130
		}
		return 1
	}
	return 0
}

func newAgent(cfg config, p provider.Provider, approve tool.Approver, limits agent.Limits) (*agent.Agent, error) {
	registry, err := tool.NewNativeRegistryWithGuidance(cfg.cwd, cfg.home, tool.ShellConfig{Env: childEnvironment(os.Environ())})
	if err != nil {
		return nil, err
	}
	executor, err := tool.NewExecutor(registry, cfg.mode, approve)
	if err != nil {
		return nil, err
	}
	return agent.NewWithTools(p, executor, limits)
}

func runPrompt(ctx context.Context, cfg config, p provider.Provider, out, diagnostics io.Writer) error {
	return runPromptResult(ctx, cfg, p, out, diagnostics).Err
}

func runPromptResult(ctx context.Context, cfg config, p provider.Provider, out, diagnostics io.Writer) runResult {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var outputErr error
	write := func(w io.Writer, text string) {
		if outputErr != nil {
			return
		}
		n, err := io.WriteString(w, text)
		if err == nil && n != len(text) {
			err = io.ErrShortWrite
		}
		if err != nil {
			outputErr = err
			cancel()
		}
	}
	if cfg.mode == tool.ModeFullAccess {
		write(diagnostics, "Warning: full-access permits unsandboxed shell commands and file changes.\n")
		if outputErr != nil {
			return runResult{Err: outputErr}
		}
	}
	// One-shot mode has no approval UI. Default permissions still fail closed.
	run, err := startRun(runCtx, cfg, p, false)
	if err != nil {
		return runResult{Err: err}
	}
	defer run.Cancel()
	for event := range run.events {
		e := event.agent
		switch e.Type {
		case agent.TextDelta:
			write(out, terminalText(e.Text))
		case agent.ReasoningDelta:
			write(diagnostics, terminalText(e.Text))
		case agent.ToolRequested:
			write(diagnostics, fmt.Sprintf("\n[tool] %s %s\n", terminalText(e.Call.Name), terminalText(toolTarget(e.Call))))
		case agent.ToolOutputDelta:
			write(diagnostics, terminalText(e.Output.Text))
		case agent.ToolCompleted:
			write(diagnostics, fmt.Sprintf("[tool] %s\n", terminalText(string(e.Result.Status))))
		case agent.ContextReduced:
			write(diagnostics, fmt.Sprintf("[context] %s\n", terminalText(e.Text)))
		case agent.ContextWarning:
			write(diagnostics, fmt.Sprintf("[context warning] %s\n", terminalText(e.Text)))
		}
	}
	result := run.Wait()
	write(out, "\n")
	result.Err = errors.Join(result.Err, outputErr)
	return result
}

func runClient(ctx context.Context, cfg config, p provider.Provider, out, diagnostics io.Writer) (runErr error) {
	dir := filepath.Join(cfg.home, "sessions")
	var s *sessionstore.Session
	var err error
	if cfg.latest {
		cfg.resume, err = sessionstore.Latest(dir, cfg.cwd)
		if err != nil {
			return err
		}
	}
	if cfg.resume != "" {
		s, err = resumeJournalSession(dir, cfg.cwd, cfg.resume)
	} else {
		s, err = sessionstore.Create(dir, cfg.cwd)
	}
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, s.Close()) }()
	if cfg.prompt == "" {
		return runInteractive(ctx, cfg, p, s, out)
	}
	if s.Interrupted() {
		fmt.Fprintln(diagnostics, "Previous run interrupted; inspect workspace changes. No tools were replayed.")
	}
	fmt.Fprintln(diagnostics, "Session:", s.ID())
	cfg.history = s.History()
	cfg.sessionID = s.ID()
	cfg.instructions, err = tool.LoadInstructions(cfg.home, cfg.cwd)
	if err != nil {
		return err
	}
	if err := s.Begin(cfg.prompt); err != nil {
		return err
	}
	var terminalStatus agent.EventType
	if err := openRunJournal(dir, &cfg); err != nil {
		return errors.Join(fmt.Errorf("save accepted input: %w", err), s.Abort())
	}
	defer func() {
		runErr = errors.Join(runErr, finishRunJournal(cfg, terminalStatus, runErr))
	}()
	if err := openRunBudget(dir, &cfg, p); err != nil {
		return errors.Join(fmt.Errorf("open run token budget: %w", err), s.Abort())
	}
	result := runPromptResult(ctx, cfg, p, out, diagnostics)
	terminalStatus = result.Status
	return finishSessionRun(s, result)
}

func agentJournalPath(dir, sessionID string) string {
	return filepath.Join(dir, sessionID+".main.journal.jsonl")
}

func resumeJournalSession(dir, root, id string) (*sessionstore.Session, error) {
	if !sessionstore.ValidID(id) {
		return nil, errors.New("invalid session ID")
	}
	if _, err := os.Lstat(agentJournalPath(dir, id)); errors.Is(err, os.ErrNotExist) {
		if _, err := sessionstore.MigrateV1(dir, root, id); err != nil {
			return nil, fmt.Errorf("migrate session: %w", err)
		}
		j, err := journal.Create(agentJournalPath(dir, id))
		if err == nil {
			if err := j.Close(); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return sessionstore.Resume(dir, root, id)
}

func openRunJournal(dir string, cfg *config) error {
	path := agentJournalPath(dir, cfg.sessionID)
	j, err := journal.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		j, err = journal.Create(path)
	}
	if err != nil {
		return err
	}
	if ops := j.UncertainOperations(); len(ops) > 0 {
		return errors.Join(fmt.Errorf("%d tool operation(s) have uncertain effects; inspect the workspace before starting a new session", len(ops)), j.Close())
	}
	cfg.taskID, cfg.agentID = rand.Text(), cfg.sessionID+":main"
	if err := j.WithOrderLock(func() error {
		return j.Append(journal.Record{
			FormatVersion: 2, RecordID: "input-" + cfg.taskID, SessionID: cfg.sessionID,
			TaskID: cfg.taskID, AgentID: cfg.agentID, Kind: journal.KindAcceptedInput,
			Input: &journal.Input{Text: cfg.prompt},
		})
	}); err != nil {
		return errors.Join(err, j.Close())
	}
	cfg.agentJournal = j
	return nil
}

func finishRunJournal(cfg config, status agent.EventType, runErr error) error {
	var budgetErr error
	if cfg.budgetJournal != nil {
		budgetErr = cfg.budgetJournal.Close()
	}
	return errors.Join(budgetErr, saveRunTerminal(cfg, status, errors.Join(runErr, budgetErr)), cfg.agentJournal.Close())
}

func openRunBudget(dir string, cfg *config, p provider.Provider) error {
	limit := cfg.runTokenBudget
	if limit == 0 {
		adapter, ok := p.(provider.CapabilityProvider)
		if !ok {
			return nil
		}
		caps := adapter.Capabilities()
		if caps.Generation <= 0 {
			return nil
		}
		input := int64(max(contextengine.MaxWireBytes, caps.Input, caps.Window))
		output := int64(caps.Generation)
		limit = math.MaxInt64
		if input <= math.MaxInt64/agent.DefaultModelTurnLimit-output-contextengine.InputTokenMargin {
			limit = (input + output + contextengine.InputTokenMargin) * agent.DefaultModelTurnLimit
		}
	}
	budget, err := journal.CreateBudgetWithLimits(filepath.Join(dir, cfg.sessionID+"."+cfg.taskID+".budget.journal.jsonl"), limit,
		map[journal.BudgetCategory]int{
			journal.BudgetOrdinary:     agent.DefaultModelTurnLimit,
			journal.BudgetNative:       contextengine.MaxSemanticGenerations * agent.DefaultModelTurnLimit,
			journal.BudgetSummary:      contextengine.MaxSemanticGenerations * agent.DefaultModelTurnLimit,
			journal.BudgetVerification: contextengine.MaxVerifications * agent.DefaultModelTurnLimit,
			journal.BudgetRetry:        contextengine.MaxTransientRetries * agent.DefaultModelTurnLimit,
			journal.BudgetHandover:     1,
		})
	cfg.budgetJournal = budget
	return err
}

func formatContextDiagnostics(d contextengine.ReductionDiagnostics) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nContext diagnostics:\n")
	fmt.Fprintf(&b, "  Tokens: %d / %d hard (drain=%d, pressure=%d, critical=%d)\n",
		d.Tokens, d.Budget.Hard, d.Budget.Drain, d.Budget.Pressure, d.Budget.Critical)
	fmt.Fprintf(&b, "  Mandatory floor (F): %d | Reserve/headroom (H): %d | Bytes: %d\n",
		d.Floor, d.Headroom, d.Bytes)
	fmt.Fprintf(&b, "  Projection: revision=%d cursor=%d protected=%d pinned_artifacts=%d\n",
		d.Revision, d.SourceCursor, d.ProtectedCount, d.PinnedArtifacts)
	fmt.Fprintf(&b, "  Reductions: scheduled=%d completed=%d no_benefit=%d failed=%d cancelled=%d\n",
		d.Stats.Scheduled, d.Stats.Completed, d.Stats.NoBenefit, d.Stats.Failed, d.Stats.Cancelled)
	if d.LastStatus != "" {
		fmt.Fprintf(&b, "  Last episode: level=%s status=%s reason=%s\n",
			terminalText(d.LastLevel), d.LastStatus, terminalText(d.LastReason))
	}
	if d.NoProgressCycles > 0 || d.L3Exhausted || d.FloorWarning || d.Frozen {
		fmt.Fprintf(&b, "  Flags: no_progress=%d l3_exhausted=%v floor_warning=%v frozen=%v\n",
			d.NoProgressCycles, d.L3Exhausted, d.FloorWarning, d.Frozen)
	}
	return b.String()
}

func inspectSessionContext(cfg config, p provider.Provider, s *sessionstore.Session) (string, contextengine.ReductionDiagnostics, error) {
	instructions, err := tool.LoadInstructions(cfg.home, cfg.cwd)
	if err != nil {
		return "", contextengine.ReductionDiagnostics{}, err
	}
	a, err := newAgent(cfg, p, nil, agent.Limits{})
	if err != nil {
		return "", contextengine.ReductionDiagnostics{}, err
	}
	path := agentJournalPath(s.Directory(), s.ID())
	var j *journal.Journal
	if opened, openErr := journal.Open(path); openErr == nil {
		j = opened
		defer j.Close()
	} else if !errors.Is(openErr, os.ErrNotExist) {
		return "", contextengine.ReductionDiagnostics{}, openErr
	}
	diag, err := a.InspectContext(agent.ConversationInput{
		History:          s.History(),
		SessionID:        s.ID(),
		TaskID:           s.ID() + "-session",
		SummaryTaskID:    s.ID() + "-session",
		AgentID:          s.ID() + ":main",
		Instructions:     instructions,
		MaxContextBytes:  cfg.contextBytes,
		MaxContextTokens: cfg.contextTokens,
		AgentJournal:     j,
	})
	if err != nil {
		return "", contextengine.ReductionDiagnostics{}, err
	}
	out := formatContextDiagnostics(diag)
	if j != nil {
		scope := sessionScope(s.ID())
		if resume, rErr := a.ResumeDiagnostics(agent.ConversationInput{
			SessionID:    scope.SessionID,
			TaskID:       scope.TaskID,
			AgentID:      scope.AgentID,
			Instructions: instructions,
			AgentJournal: j,
		}, nil); rErr == nil && resume != nil {
			out += formatResumeDiagnostics(resume)
		}
	}
	return out, diag, nil
}

func runManualCompact(ctx context.Context, cfg config, p provider.Provider, s *sessionstore.Session, focus string) (string, contextengine.ReductionDiagnostics, error) {
	instructions, err := tool.LoadInstructions(cfg.home, cfg.cwd)
	if err != nil {
		return "", contextengine.ReductionDiagnostics{}, err
	}
	a, err := newAgent(cfg, p, nil, agent.Limits{})
	if err != nil {
		return "", contextengine.ReductionDiagnostics{}, err
	}
	path := agentJournalPath(s.Directory(), s.ID())
	j, err := journal.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		j, err = journal.Create(path)
	}
	if err != nil {
		return "", contextengine.ReductionDiagnostics{}, err
	}
	defer j.Close()
	if ops := j.UncertainOperations(); len(ops) > 0 {
		return "", contextengine.ReductionDiagnostics{}, fmt.Errorf("%d tool operation(s) have uncertain effects; inspect the workspace before compacting", len(ops))
	}
	taskCfg := cfg
	taskCfg.sessionID = s.ID()
	taskCfg.taskID = "compact-" + rand.Text()
	taskCfg.agentID = s.ID() + ":main"
	if err := openRunBudget(s.Directory(), &taskCfg, p); err != nil {
		return "", contextengine.ReductionDiagnostics{}, err
	}
	if taskCfg.budgetJournal != nil {
		defer taskCfg.budgetJournal.Close()
	}
	outcome, diag, err := a.Compact(ctx, agent.ConversationInput{
		History:          s.History(),
		SessionID:        taskCfg.sessionID,
		TaskID:           s.ID() + "-session",
		SummaryTaskID:    s.ID() + "-session",
		AgentID:          taskCfg.agentID,
		Instructions:     instructions,
		MaxContextBytes:  cfg.contextBytes,
		MaxContextTokens: cfg.contextTokens,
		AgentJournal:     j,
		BudgetJournal:    taskCfg.budgetJournal,
	}, focus)
	if err != nil {
		return "", diag, err
	}
	summary := fmt.Sprintf("\nCompaction %s (%s): %d -> %d tokens (revision %d). %s\n",
		outcome.Status, terminalText(outcome.Level), outcome.BeforeTokens, outcome.AfterTokens, outcome.NewRevision, terminalText(outcome.Reason))
	return summary, diag, nil
}

func saveRunTerminal(cfg config, status agent.EventType, runErr error) error {
	terminal := journal.Terminal{Status: journal.TerminalCompleted}
	switch {
	case status == agent.RunCancelled || errors.Is(runErr, context.Canceled):
		terminal.Status = journal.TerminalCancelled
	case status == agent.RunLimitReached:
		terminal.Status, terminal.Reason = journal.TerminalFailed, "run limit reached"
	case runErr != nil:
		terminal.Status = journal.TerminalFailed
	}
	if err := cfg.agentJournal.Append(journal.Record{
		FormatVersion: 2, RecordID: "terminal-" + cfg.taskID, SessionID: cfg.sessionID,
		TaskID: cfg.taskID, AgentID: cfg.agentID, Kind: journal.KindTerminal,
		Terminal: &terminal,
	}); err != nil {
		return fmt.Errorf("save run terminal record: %w", err)
	}
	return nil
}

func finishSessionRun(s *sessionstore.Session, result runResult) error {
	if result.Err != nil || result.Status != agent.RunCompleted {
		if result.Err == nil {
			result.Err = errors.New("run did not complete")
		}
		return errors.Join(result.Err, s.Abort())
	}
	if err := s.Complete(result.Conversation.Messages, result.Conversation.Usage); err != nil {
		return errors.Join(fmt.Errorf("agent completed, but session history was not saved; inspect workspace and resume only the last durable turn: %w", err), s.Abort())
	}
	return nil
}

// Model text and tool metadata are untrusted terminal input. Retain ordinary
// text, newlines and tabs but never render control or formatting characters.
func terminalText(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, s)
}

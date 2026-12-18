// Package client composes the agent with a local command-line interface.
package client

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/ckyong826/gocode/internal/agent"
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
		}
	}
	result := run.Wait()
	write(out, "\n")
	result.Err = errors.Join(result.Err, outputErr)
	return result
}

func runClient(ctx context.Context, cfg config, p provider.Provider, out, diagnostics io.Writer) (runErr error) {
	if cfg.runTokenBudget > 0 && (cfg.prompt == "" || cfg.resume != "" || cfg.latest) {
		return errors.New("--run-token-budget requires a new one-shot prompt")
	}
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
		s, err = sessionstore.Resume(dir, cfg.cwd, cfg.resume)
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
	if cfg.resume == "" {
		cfg.taskID, cfg.agentID = rand.Text(), s.ID()+":main"
		cfg.agentJournal, err = openOneShotJournal(dir, cfg)
		if err != nil {
			return errors.Join(fmt.Errorf("save accepted input: %w", err), s.Abort())
		}
		defer func() {
			runErr = errors.Join(runErr, saveOneShotTerminal(cfg, terminalStatus, runErr), cfg.agentJournal.Close())
		}()
	}
	if cfg.runTokenBudget > 0 {
		cfg.budgetJournal, err = journal.CreateBudget(filepath.Join(dir, s.ID()+".budget.journal.jsonl"), cfg.runTokenBudget)
		if err != nil {
			return errors.Join(fmt.Errorf("open run token budget: %w", err), s.Abort())
		}
		defer func() { runErr = errors.Join(runErr, cfg.budgetJournal.Close()) }()
	}
	result := runPromptResult(ctx, cfg, p, out, diagnostics)
	terminalStatus = result.Status
	return finishSessionRun(s, result)
}

func openOneShotJournal(dir string, cfg config) (*journal.Journal, error) {
	j, err := journal.Create(filepath.Join(dir, cfg.sessionID+".main.journal.jsonl"))
	if err != nil {
		return nil, err
	}
	if err := j.Append(journal.Record{
		FormatVersion: 2, RecordID: "input-" + cfg.taskID, SessionID: cfg.sessionID,
		TaskID: cfg.taskID, AgentID: cfg.agentID, Kind: journal.KindAcceptedInput,
		Input: &journal.Input{Text: cfg.prompt},
	}); err != nil {
		return nil, errors.Join(err, j.Close())
	}
	return j, nil
}

func saveOneShotTerminal(cfg config, status agent.EventType, runErr error) error {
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

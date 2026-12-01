// Package client composes the agent with a local command-line interface.
package client

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/ckyong826/gocode/internal/tool"
)

// RunCLI executes one prompt. Interactive input, approvals and session
// persistence belong to later client increments.
func RunCLI(ctx context.Context, args []string, out, diagnostics io.Writer) int {
	cfg, err := parseConfig(args, os.Getenv, diagnostics)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(diagnostics, "gocode:", terminalText(err.Error()))
		return 2
	}
	p, err := openai.New(openai.Config{Dialect: cfg.dialect, Model: cfg.model, APIKey: cfg.key})
	if err == nil {
		err = runPrompt(ctx, cfg, p, out, diagnostics)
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

func newAgent(cfg config, p provider.Provider, approve tool.Approver) (*agent.Agent, error) {
	registry, err := tool.NewNativeRegistry(cfg.cwd, tool.ShellConfig{Env: childEnvironment(os.Environ())})
	if err != nil {
		return nil, err
	}
	executor, err := tool.NewExecutor(registry, cfg.mode, approve)
	if err != nil {
		return nil, err
	}
	return agent.NewWithTools(p, executor, agent.Limits{})
}

func runPrompt(ctx context.Context, cfg config, p provider.Provider, out, diagnostics io.Writer) error {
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
			return outputErr
		}
	}
	// One-shot mode has no approval UI. Default permissions still fail closed.
	run, err := startRun(runCtx, cfg, p, false)
	if err != nil {
		return err
	}
	defer run.Cancel()
	for event := range run.events {
		e := event.agent
		switch e.Type {
		case agent.TextDelta:
			write(out, terminalText(e.Text))
		case agent.ToolRequested:
			write(diagnostics, fmt.Sprintf("\n[tool] %s\n", terminalText(e.Call.Name)))
		case agent.ToolCompleted:
			write(diagnostics, fmt.Sprintf("[tool] %s\n", terminalText(string(e.Result.Status))))
		}
	}
	result := run.Wait()
	write(out, "\n")
	return errors.Join(result.Err, outputErr)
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

package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider/openai"
)

func configCommand(name string) bool {
	switch name {
	case "setup", "login", "logout", "config":
		return true
	default:
		return false
	}
}

// Configuration commands never launch the agent or make model requests.
// Explicit setup is the exception: it returns a configured session to the
// normal client entry point after the wizard commits.
func manageConfig(ctx context.Context, args []string, out, diagnostics io.Writer, cfg config, store credentialStore) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch args[0] {
	case "config":
		if len(args) == 1 {
			_, err := fmt.Fprintf(out, "Provider: %s\nModel: %s\nMode: %s\nThinking: %t\nSettings: %s\nEnvironment and flags override saved preferences. API keys are never displayed.\n", cfg.dialect, terminalText(cfg.model), cfg.mode, cfg.thinking, terminalText(cfg.home))
			return err
		}
		if len(args) > 1 && args[1] == "test" {
			if len(args) != 3 || args[2] != "--allow-api-call" {
				return errors.New("usage: gocode config test --allow-api-call (may incur API charges)")
			}
			return testConnection(ctx, cfg, store, out)
		}
		if len(args) != 4 || args[1] != "set" || args[2] != "model" || strings.TrimSpace(args[3]) == "" {
			return errors.New("usage: gocode config [set model MODEL | test --allow-api-call]")
		}
		if err := updateSettings(cfg.home, func(s *localSettings) {
			if s.Provider != string(cfg.dialect) {
				s.Thinking = false
			}
			s.Provider, s.Model = string(cfg.dialect), args[3]
		}); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, "Model preference saved for the selected provider. Environment overrides still apply.")
		return err
	case "login", "logout":
		if len(args) > 2 {
			return errors.New("usage: gocode login|logout [openai|deepseek]")
		}
		if len(args) == 2 {
			cfg.dialect = openai.Dialect(args[1])
		}
		if _, err := credentialTarget(cfg.home, cfg.dialect); err != nil {
			return err
		}
		if args[0] == "logout" {
			if err := withSettingsLock(cfg.home, func(localSettings) error {
				if err := store.remove(cfg.dialect); err != nil {
					return errStoreUnavailable
				}
				return nil
			}); err != nil {
				return err
			}
			_, err := fmt.Fprintln(out, "Saved credential removed. Environment credentials are unchanged.")
			return err
		}
		choice, err := runSetupWizard(ctx, cfg, true, out)
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := applyLogin(cfg.home, store, choice); err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, "Saved credential updated. Environment credentials take precedence.")
		return err
	default:
		return errors.New("unknown configuration command")
	}
}

func configureStartup(ctx context.Context, cfg config, store credentialStore, out io.Writer) (config, error) {
	choice, err := runSetupWizard(ctx, cfg, false, out)
	if err != nil {
		return config{}, err
	}
	if ctx.Err() != nil {
		return config{}, ctx.Err()
	}
	next, err := configuredChoice(cfg, choice, os.Getenv, store)
	if err != nil {
		return config{}, err
	}
	if _, err := openai.New(openai.Config{Dialect: next.dialect, Model: next.model, APIKey: next.key, Thinking: next.thinking}); err != nil {
		return config{}, err
	}
	if err := ctx.Err(); err != nil {
		return config{}, err
	}
	if err := applySetup(cfg.home, store, choice); err != nil {
		return config{}, err
	}
	fmt.Fprintln(out, "Setup complete. Environment overrides apply on the next launch. No connection test was made.")
	return next, nil
}

func testConnection(ctx context.Context, cfg config, store credentialStore, out io.Writer) error {
	cfg, err := completeConfig(cfg, "", os.Getenv, terminalCredentialLookup(out, store))
	if err != nil {
		return err
	}
	p, err := openai.New(openai.Config{Dialect: cfg.dialect, Model: cfg.model, APIKey: cfg.key, MaxCompletionTokens: 128})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := fmt.Fprintln(out, "Testing provider connection (one short model request; charges may apply)."); err != nil {
		return err
	}
	// No workspace, tools, conversation history or output text is passed
	// through this check; use the existing agent stream lifecycle.
	if err := agent.New(p).Run(ctx, "Reply OK.", func(agent.AgentEvent) {}); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "Provider connection verified.")
	return err
}

// Headless runs use explicit environment credentials, so they never open a
// desktop keyring unlock dialog. Interactive runs may use the OS store.
func terminalCredentialLookup(out io.Writer, store credentialStore) credentialLookup {
	if !interactiveTerminal(out) {
		return nil
	}
	return store.get
}

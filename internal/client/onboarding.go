package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/ckyong826/gocode/internal/provider/openai"
	"golang.org/x/term"
)

type setupChoice struct {
	dialect openai.Dialect
	model   string
	key     string
	persist bool
	reuse   bool
}

// Store the credential before committing settings. A failed settings write
// restores the previous key where possible; a crash between stores is not
// transactional. Serialize setup/login/logout for a single config home.
func applySetup(ctx context.Context, home string, store credentialStore, choice setupChoice) error {
	if !choice.reuse {
		if err := validCredential(choice.dialect, choice.key); err != nil {
			return err
		}
	}
	if choice.model == "" {
		return errors.New("model required")
	}
	// Once confirmed, finish commit or rollback despite caller cancellation.
	ctx = context.WithoutCancel(ctx)
	return withSettingsLock(home, func(s localSettings) error {
		if s.Provider != string(choice.dialect) {
			s.Thinking = false
		}
		s.Provider, s.Model = string(choice.dialect), choice.model
		if err := validateSettings(s); err != nil {
			return err
		}
		if choice.reuse || !choice.persist {
			return saveSettings(home, s)
		}
		old, err := store.get(ctx, choice.dialect)
		if err != nil {
			return errStoreUnavailable
		}
		if err := store.put(ctx, choice.dialect, choice.key); err != nil {
			return errStoreUnavailable
		}
		if err := saveSettings(home, s); err != nil {
			var rollback error
			if old == "" {
				rollback = store.remove(ctx, choice.dialect)
			} else {
				rollback = store.put(ctx, choice.dialect, old)
			}
			if rollback != nil {
				return errors.New("settings not saved; credential rollback failed; run gocode login or logout to recover")
			}
			return err
		}
		return nil
	})
}

func interactiveTerminal(out io.Writer) bool {
	f, ok := out.(*os.File)
	return ok && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(f.Fd()))
}

var errSetupCancelled = errors.New("setup cancelled")

type setupWizard struct {
	choice    setupChoice
	stage     int
	loginOnly bool
	saveOnly  bool
	accepted  bool
	cancelled bool
	message   string
}

func (m *setupWizard) Init() tea.Cmd { return nil }

func (m *setupWizard) View() string {
	if m.cancelled || m.accepted {
		return ""
	}
	var prompt string
	switch m.stage {
	case 0:
		prompt = fmt.Sprintf("Provider: %s\n↑/↓ switch provider · Enter continue", m.choice.dialect)
	case 1:
		prompt = "Model ID: " + terminalText(m.choice.model) + "▌\nEnter continue"
	case 2:
		prompt = fmt.Sprintf("API key (%s): %s▌\nInput masked · Enter continue", m.choice.dialect, strings.Repeat("•", min(16, utf8.RuneCountInString(m.choice.key))))
		if !m.loginOnly {
			prompt += "\nLeave blank to reuse an environment/saved key"
		}
	case 3:
		mode := "Save API key in OS credential store"
		if !m.choice.persist {
			mode = "Use key for this session only"
			if !m.loginOnly {
				mode += " (save model preferences)"
			}
		}
		if m.choice.reuse {
			prompt = "Save model preferences; reuse existing key\nEnter confirm setup"
		} else {
			prompt = mode + "\n↑/↓ switch · Enter confirm setup"
		}
	}
	return "GoCode · Setup\n\n" + prompt + "\n" + m.message + "\nShift+Tab back · Ctrl+U clear · Esc cancel\n"
}

func (m *setupWizard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}
	m.message = ""
	switch k.Type {
	case tea.KeyEsc, tea.KeyCtrlC, tea.KeyCtrlD:
		m.cancelled = true
		m.choice.key = ""
		return m, tea.Quit
	case tea.KeyShiftTab:
		if m.stage > 0 && (!m.loginOnly || m.stage > 2) {
			if m.stage == 2 {
				m.choice.key = ""
			}
			m.stage--
			m.choice.reuse = false
		}
	case tea.KeyCtrlU:
		if m.stage == 1 {
			m.choice.model = ""
		} else if m.stage == 2 {
			m.choice.key = ""
		}
	case tea.KeyUp, tea.KeyDown, tea.KeyLeft, tea.KeyRight:
		if m.stage == 0 {
			if m.choice.dialect == openai.DialectOpenAI {
				m.choice.dialect, m.choice.model = openai.DialectDeepSeek, "deepseek-flash"
			} else {
				m.choice.dialect, m.choice.model = openai.DialectOpenAI, ""
			}
		} else if m.stage == 3 && !m.choice.reuse {
			m.choice.persist = !m.choice.persist
		}
	case tea.KeyEnter:
		switch m.stage {
		case 0:
			m.stage = 1
		case 1:
			if strings.TrimSpace(m.choice.model) == "" || validateSettings(localSettings{Provider: string(m.choice.dialect), Model: m.choice.model}) != nil {
				m.message = "Enter a valid model ID."
				return m, nil
			}
			m.stage = 2
		case 2:
			m.choice.reuse = !m.loginOnly && m.choice.key == ""
			if !m.choice.reuse && validCredential(m.choice.dialect, m.choice.key) != nil {
				m.message = "Enter a valid API key."
				return m, nil
			}
			if m.saveOnly {
				m.accepted = true
				return m, tea.Quit
			}
			m.stage = 3
		case 3:
			m.accepted = true
			return m, tea.Quit
		}
	case tea.KeyBackspace, tea.KeyCtrlH:
		var field *string
		if m.stage == 1 {
			field = &m.choice.model
		} else if m.stage == 2 {
			field = &m.choice.key
		}
		if field != nil && *field != "" {
			_, size := utf8.DecodeLastRuneInString(*field)
			*field = (*field)[:len(*field)-size]
		}
	case tea.KeyRunes, tea.KeySpace:
		value := string(k.Runes)
		if k.Type == tea.KeySpace {
			value = " "
		}
		if terminalText(value) != value || strings.ContainsAny(value, "\r\n\t") {
			return m, nil
		}
		if m.stage == 1 && len(m.choice.model)+len(value) <= 256 {
			m.choice.model += value
		} else if m.stage == 2 && len(m.choice.key)+len(value) <= 2560 {
			m.choice.key += value
		}
	}
	return m, nil
}

func runSetupWizard(ctx context.Context, cfg config, loginOnly bool, out io.Writer) (setupChoice, error) {
	if !interactiveTerminal(out) {
		return setupChoice{}, errors.New("setup requires an interactive terminal; use provider environment variables in scripts")
	}
	m := &setupWizard{choice: setupChoice{dialect: cfg.dialect, model: cfg.model, persist: true}, loginOnly: loginOnly, saveOnly: loginOnly}
	if loginOnly {
		m.stage = 2
	}
	_, err := tea.NewProgram(m, tea.WithContext(ctx), tea.WithoutSignalHandler(), tea.WithInput(os.Stdin), tea.WithOutput(out)).Run()
	if err != nil || ctx.Err() != nil || !m.accepted {
		m.choice.key = ""
		return setupChoice{}, errSetupCancelled
	}
	return m.choice, nil
}

func configuredChoice(ctx context.Context, cfg config, choice setupChoice, getenv func(string) string, store credentialStore) (config, error) {
	if cfg.dialect != choice.dialect {
		cfg.thinking = false
	}
	cfg.dialect, cfg.model = choice.dialect, choice.model
	next, err := completeConfig(cfg, choice.key, getenv, storeLookup(ctx, store))
	if ctx.Err() != nil {
		return config{}, ctx.Err()
	}
	return next, err
}

func applyLogin(ctx context.Context, home string, store credentialStore, choice setupChoice) error {
	if err := validCredential(choice.dialect, choice.key); err != nil {
		return err
	}
	if !choice.persist {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	return withConfigLock(home, func() error {
		if err := store.put(ctx, choice.dialect, choice.key); err != nil {
			return errStoreUnavailable
		}
		return nil
	})
}

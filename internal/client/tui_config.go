package client

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/ckyong826/gocode/internal/provider/openai"
	sessionstore "github.com/ckyong826/gocode/internal/session"
)

func (m *terminalModel) configureKey(key tea.KeyMsg) tea.Cmd {
	w := m.wizard
	w.Update(key)
	if w.cancelled {
		m.wizard = nil
		m.appendLog("Configuration cancelled.")
		return nil
	}
	if !w.accepted {
		return nil
	}
	choice, loginOnly := w.choice, w.loginOnly
	w.choice.key = ""
	m.wizard = nil
	cfg, previous := m.cfg, m.session
	m.activity = "Saving configuration"
	return m.startIO(ioConfigure, func(ctx context.Context) localIOResult {
		return commitInteractiveConfig(ctx, cfg, previous, nativeCredentialStore{home: cfg.home}, choice, loginOnly, os.Getenv)
	})
}

// Only the local I/O worker owns the session here. A provider change starts
// a new session; existing history and approvals are not carried across it.
func commitInteractiveConfig(ctx context.Context, cfg config, previous *sessionstore.Session, store credentialStore, choice setupChoice, loginOnly bool, getenv func(string) string) localIOResult {
	if err := ctx.Err(); err != nil {
		return localIOResult{err: err}
	}
	if loginOnly && (choice.dialect != cfg.dialect || choice.model != cfg.model || choice.reuse) {
		return localIOResult{err: errors.New("login can only replace the active provider credential")}
	}
	if choice.reuse && choice.dialect == cfg.dialect {
		choice.key = cfg.key
	}
	nextCfg, err := configuredChoice(ctx, cfg, choice, getenv, store)
	if err != nil {
		return localIOResult{err: err}
	}
	if nextCfg.dialect != cfg.dialect || nextCfg.model != cfg.model {
		nextCfg.clearModelProfile()
	}
	p, err := openai.New(nextCfg.modelProviderConfig())
	if err != nil {
		return localIOResult{err: err}
	}
	if err := ctx.Err(); err != nil {
		return localIOResult{err: err}
	}
	var next *sessionstore.Session
	if nextCfg.dialect != cfg.dialect {
		next, err = sessionstore.Create(filepath.Join(cfg.home, "sessions"), cfg.cwd)
		if err != nil {
			return localIOResult{err: err}
		}
		nextCfg.history = nil
		nextCfg.resume, nextCfg.latest = "", false
	}
	closeNew := func(err error) localIOResult {
		if next != nil {
			err = errors.Join(err, next.DiscardNew())
		}
		return localIOResult{err: err}
	}
	if err := ctx.Err(); err != nil {
		return closeNew(err)
	}
	// After confirmation, finish the settings/credential transaction even
	// when cancellation arrives. Never leave a partially applied active UI.
	if loginOnly {
		err = applyLogin(ctx, cfg.home, store, choice)
	} else {
		err = applySetup(ctx, cfg.home, store, choice)
	}
	if err != nil {
		return closeNew(err)
	}
	active := previous
	if next != nil {
		if err := previous.Close(); err != nil {
			return localIOResult{err: errors.Join(err, next.Close()), fatal: true}
		}
		active = next
	}
	return localIOResult{cfg: &nextCfg, provider: p, session: next, contextBytes: measureSessionContext(nextCfg, p, active)}
}

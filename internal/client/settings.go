package client

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/ckyong826/gocode/internal/tool"
)

func configHome(getenv func(string) string) (string, error) {
	if home := getenv("GOCODE_HOME"); home != "" {
		return filepath.Abs(home)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "gocode"), nil
}

func validateSettings(s localSettings) error {
	switch openai.Dialect(s.Provider) {
	case "", openai.DialectOpenAI, openai.DialectDeepSeek:
	default:
		return errors.New("unsupported saved provider")
	}
	if s.Model != "" && (strings.TrimSpace(s.Model) != s.Model || len(s.Model) > 256 || terminalText(s.Model) != s.Model || strings.ContainsAny(s.Model, "\r\n\t")) {
		return errors.New("invalid saved model")
	}
	switch tool.Mode(s.Mode) {
	case "", tool.ModeDefault, tool.ModeReadOnly:
	default:
		return errors.New("saved mode must be default or read-only; full-access requires explicit --mode flag")
	}
	if s.ContextBytes < 0 || s.ContextBytes > agent.DefaultContextBytes {
		return errors.New("invalid saved context byte budget")
	}
	if s.Thinking && s.Provider == string(openai.DialectOpenAI) {
		return errors.New("thinking is supported only for DeepSeek")
	}
	return nil
}

// Serialize GoCode settings writers. A crash can leave a stale lock; remove
// it only after confirming no configuration command is running.
func withConfigLock(home string, edit func() error) error {
	if err := os.MkdirAll(home, 0700); err != nil {
		return errors.New("cannot create configuration directory")
	}
	info, err := os.Lstat(home)
	if err != nil || !info.IsDir() {
		return errors.New("configuration directory must be a directory, not a symlink")
	}
	path := filepath.Join(home, "settings.lock")
	lock, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("settings locked or unavailable; close other configuration commands")
	}
	defer os.Remove(path)
	if err := lock.Close(); err != nil {
		return errors.New("cannot close settings lock")
	}
	return edit()
}

// Credential recovery needs the same writer lock, but not valid preferences.
func withSettingsLock(home string, edit func(localSettings) error) error {
	return withConfigLock(home, func() error {
		settings, err := loadSettings(home)
		if err != nil {
			return err
		}
		return edit(settings)
	})
}

func updateSettings(home string, change func(*localSettings)) error {
	return withSettingsLock(home, func(settings localSettings) error {
		change(&settings)
		return saveSettings(home, settings)
	})
}

// Caller owns the settings lock. Write in the same directory, sync, close,
// then replace. Readers see the old or new complete document on Unix.
func saveSettings(home string, settings localSettings) error {
	if err := validateSettings(settings); err != nil {
		return err
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return errors.New("cannot encode settings")
	}
	f, err := os.CreateTemp(home, ".settings-*")
	if err != nil {
		return errors.New("cannot create settings temporary file")
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return errors.New("cannot write settings")
	}
	err = errors.Join(f.Sync(), f.Close())
	if err != nil {
		return errors.New("cannot sync settings")
	}
	if err := os.Rename(f.Name(), filepath.Join(home, "settings.json")); err != nil {
		return errors.New("cannot replace settings")
	}
	return nil
}

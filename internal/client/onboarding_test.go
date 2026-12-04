package client

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider/openai"
)

type memoryCredentials struct {
	keys map[openai.Dialect]string
	err  error
}

func (m *memoryCredentials) get(d openai.Dialect) (string, error) {
	return m.keys[d], m.err
}

func (m *memoryCredentials) put(d openai.Dialect, key string) error {
	if m.err != nil {
		return m.err
	}
	m.keys[d] = key
	return nil
}

func (m *memoryCredentials) remove(d openai.Dialect) error {
	delete(m.keys, d)
	return m.err
}

func TestF004_SaveSettingsPreservesPreferences(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"mode":"read-only","context_bytes":1234,"thinking":true,"provider":"deepseek","model":"old"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := updateSettings(home, func(s *localSettings) {
		s.Provider, s.Model, s.Thinking = "openai", "new", false
	}); err != nil {
		t.Fatal(err)
	}
	s, err := loadSettings(home)
	if err != nil || s.Provider != "openai" || s.Model != "new" || s.Mode != "read-only" || s.ContextBytes != 1234 || s.Thinking {
		t.Fatal("settings update lost unrelated preferences")
	}
	if err := updateSettings(home, func(s *localSettings) { s.Mode = "full-access" }); err == nil {
		t.Fatal("persisted full-access")
	}
	s, _ = loadSettings(home)
	if s.Mode != "read-only" {
		t.Fatal("invalid update changed saved settings")
	}
}

func TestF005_SetupStoresOnlyNonSecretSettings(t *testing.T) {
	home := t.TempDir()
	store := &memoryCredentials{keys: map[openai.Dialect]string{}}
	choice := setupChoice{dialect: openai.DialectDeepSeek, model: "deepseek-flash", key: "synthetic-private-key", persist: true}
	if err := applySetup(home, store, choice); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, "settings.json"))
	if err != nil || strings.Contains(string(data), choice.key) || store.keys[choice.dialect] != choice.key {
		t.Fatal("key stored incorrectly")
	}
	if err := store.remove(choice.dialect); err != nil {
		t.Fatal(err)
	}
	if key, _ := store.get(choice.dialect); key != "" {
		t.Fatal("logout retained saved key")
	}
}

func TestF006_SetupFailureAndSessionOnly(t *testing.T) {
	home := t.TempDir()
	store := &memoryCredentials{keys: map[openai.Dialect]string{}, err: errors.New("private storage error")}
	choice := setupChoice{dialect: openai.DialectDeepSeek, model: "deepseek-flash", key: "synthetic-key", persist: true}
	if err := applySetup(home, store, choice); err == nil || strings.Contains(err.Error(), "private storage error") {
		t.Fatal("storage failure not redacted")
	}
	if _, err := os.Stat(filepath.Join(home, "settings.json")); !os.IsNotExist(err) {
		t.Fatal("failed credential operation changed settings")
	}
	choice.persist = false
	if err := applySetup(home, store, choice); err != nil {
		t.Fatal(err)
	}
	if len(store.keys) != 0 {
		t.Fatal("session-only stored credential")
	}
}

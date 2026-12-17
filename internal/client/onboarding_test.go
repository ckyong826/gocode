package client

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/ckyong826/gocode/internal/provider/openai"
	sessionstore "github.com/ckyong826/gocode/internal/session"
	"github.com/ckyong826/gocode/internal/tool"
)

type memoryCredentials struct {
	keys map[openai.Dialect]string
	err  error
}

func (m *memoryCredentials) get(_ context.Context, d openai.Dialect) (string, error) {
	return m.keys[d], m.err
}

func (m *memoryCredentials) put(_ context.Context, d openai.Dialect, key string) error {
	if m.err != nil {
		return m.err
	}
	m.keys[d] = key
	return nil
}

func (m *memoryCredentials) remove(_ context.Context, d openai.Dialect) error {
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
	if err := applySetup(context.Background(), home, store, choice); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, "settings.json"))
	if err != nil || strings.Contains(string(data), choice.key) || store.keys[choice.dialect] != choice.key {
		t.Fatal("key stored incorrectly")
	}
	if err := store.remove(context.Background(), choice.dialect); err != nil {
		t.Fatal(err)
	}
	if key, _ := store.get(context.Background(), choice.dialect); key != "" {
		t.Fatal("logout retained saved key")
	}
}

func TestF006_SetupFailureAndSessionOnly(t *testing.T) {
	home := t.TempDir()
	store := &memoryCredentials{keys: map[openai.Dialect]string{}, err: errors.New("private storage error")}
	choice := setupChoice{dialect: openai.DialectDeepSeek, model: "deepseek-flash", key: "synthetic-key", persist: true}
	if err := applySetup(context.Background(), home, store, choice); err == nil || strings.Contains(err.Error(), "private storage error") {
		t.Fatal("storage failure not redacted")
	}
	if _, err := os.Stat(filepath.Join(home, "settings.json")); !os.IsNotExist(err) {
		t.Fatal("failed credential operation changed settings")
	}
	choice.persist = false
	if err := applySetup(context.Background(), home, store, choice); err != nil {
		t.Fatal(err)
	}
	if len(store.keys) != 0 {
		t.Fatal("session-only stored credential")
	}
}

func TestF007_StrictSettingsAndProviderDefaults(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "settings.json")
	for _, invalid := range []string{
		`{"model":"one","model":"two"}`,
		`{"Model":"wrong-case"}`,
		`{"api_key":"synthetic-secret"}`,
		`{"model":null}`,
		`{"mode":"full-access"}`,
	} {
		if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadSettings(home); err == nil || strings.Contains(err.Error(), "synthetic-secret") {
			t.Fatal("invalid settings accepted or secret disclosed")
		}
	}
	if err := os.WriteFile(path, []byte(`{"provider":"deepseek","model":"saved-deepseek","thinking":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	env := func(name string) string {
		if name == "GOCODE_HOME" {
			return home
		}
		return ""
	}
	cfg, err := readConfigOptions([]string{"--provider", "openai", "--cwd", home}, env, &bytes.Buffer{})
	if err != nil || cfg.model != "" || cfg.thinking {
		t.Fatal("saved model or thinking leaked across providers")
	}
}

func TestF008_WizardMasksAndCancels(t *testing.T) {
	m := &terminalModel{ctx: context.Background(), cfg: config{dialect: openai.DialectDeepSeek, model: "deepseek-flash"}, width: 80, height: 24}
	m.command("/login")
	if m.wizard == nil {
		t.Fatal("login wizard not opened")
	}
	secret := "synthetic-private-key"
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(secret)})
	if strings.Contains(m.View(), secret) || len(m.input) != 0 || len(m.inputHistory) != 0 {
		t.Fatal("secret entered ordinary UI or history")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.wizard != nil || m.io != nil || strings.Contains(m.View(), secret) {
		t.Fatal("cancelled wizard retained secret or started persistence")
	}
	m.command("/login " + secret)
	if m.wizard != nil || strings.Contains(m.View(), secret) {
		t.Fatal("login accepted an argument")
	}
}

func TestF009_ProviderSwitchStartsNewSession(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	s, err := sessionstore.Create(filepath.Join(home, "sessions"), root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cfg := config{dialect: openai.DialectDeepSeek, model: "deepseek-flash", key: "old-key", home: home, cwd: root, mode: tool.ModeDefault, thinking: true}
	store := &memoryCredentials{keys: map[openai.Dialect]string{openai.DialectOpenAI: "other-key"}}
	choice := setupChoice{dialect: openai.DialectOpenAI, model: "example-model", reuse: true}
	result := commitInteractiveConfig(context.Background(), cfg, s, store, choice, false, func(string) string { return "" })
	if result.err != nil || result.session == nil || result.cfg == nil {
		t.Fatal("provider switch failed")
	}
	defer result.session.Close()
	if result.session.ID() == s.ID() || len(result.session.History()) != 0 || result.cfg.key != "other-key" || result.cfg.thinking {
		t.Fatal("provider switch retained incompatible state")
	}
	if store.keys[openai.DialectOpenAI] != "other-key" {
		t.Fatal("reuse unexpectedly mutated credential")
	}
}

func TestF010_ConfigCommandsDoNotPromptOrCallModel(t *testing.T) {
	t.Setenv("GOCODE_HOME", t.TempDir())
	t.Setenv("GOCODE_PROVIDER", "deepseek")
	t.Setenv("GOCODE_MODEL", "")
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"config"}, 0},
		{[]string{"config", "set", "model", "example"}, 0},
		{[]string{"config", "test"}, 2},
		{[]string{"setup"}, 2},
		{[]string{"login"}, 2},
		{[]string{"--help"}, 0},
	} {
		var out, diagnostics bytes.Buffer
		if code := RunCLI(context.Background(), tc.args, &out, &diagnostics); code != tc.code {
			t.Fatalf("configuration command %v: exit %d", tc.args, code)
		}
	}
}

func TestF011_NativeCredentialRoundTrip(t *testing.T) {
	if os.Getenv("GOCODE_TEST_OS_CREDENTIALS") != "1" {
		t.Skip("requires explicitly opted-in OS credential store")
	}
	store := nativeCredentialStore{home: t.TempDir()}
	for _, d := range []openai.Dialect{openai.DialectOpenAI, openai.DialectDeepSeek} {
		d := d
		t.Cleanup(func() {
			if err := store.remove(context.Background(), d); err != nil {
				t.Error("cannot remove synthetic credential")
			}
		})
		if err := store.put(context.Background(), d, "synthetic-"+string(d)); err != nil {
			t.Fatal("OS credential write failed")
		}
	}
	for _, d := range []openai.Dialect{openai.DialectOpenAI, openai.DialectDeepSeek} {
		got, err := store.get(context.Background(), d)
		if err != nil || got != "synthetic-"+string(d) {
			t.Fatal("OS credential read or provider separation failed")
		}
		if err := store.remove(context.Background(), d); err != nil {
			t.Fatal("OS credential deletion failed")
		}
		if got, err := store.get(context.Background(), d); err != nil || got != "" {
			t.Fatal("credential remained after deletion")
		}
	}
}

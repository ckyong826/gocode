package client

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ckyong826/gocode/internal/provider/openai"
	"github.com/ckyong826/gocode/internal/tool"
)

func TestF012_KeyringLookupRequiresInteractiveIntent(t *testing.T) {
	for _, tc := range []struct {
		interactive, terminal, ci, want bool
	}{
		{true, true, false, true},
		{false, true, false, false},
		{true, false, false, false},
		{true, true, true, false},
	} {
		if allowCredentialLookup(tc.interactive, tc.terminal, tc.ci) != tc.want {
			t.Fatal("unexpected keyring access policy")
		}
	}
}

func TestF013_FinalProviderDeterminesSavedModel(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"provider":"openai","model":"saved-openai"}`), 0600); err != nil {
		t.Fatal(err)
	}
	env := func(name string) string {
		switch name {
		case "GOCODE_HOME":
			return home
		case "GOCODE_PROVIDER":
			return "deepseek"
		default:
			return ""
		}
	}
	cfg, err := readConfigOptions([]string{"--provider", "openai", "--cwd", home}, env, &bytes.Buffer{})
	if err != nil || cfg.model != "saved-openai" || cfg.dialect != openai.DialectOpenAI {
		t.Fatal("explicit provider did not restore its saved model")
	}
	cfg, err = readConfigOptions([]string{"--cwd", home}, env, &bytes.Buffer{})
	if err != nil || cfg.model != "deepseek-flash" {
		t.Fatal("environment provider inherited another provider's model")
	}
}

func TestF015_FailedProviderSwitchDiscardsNewSession(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	dir := filepath.Join(home, "sessions")
	s, err := createSession(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cfg := config{dialect: openai.DialectDeepSeek, model: "deepseek-flash", key: "old-key", home: home, cwd: root, mode: tool.ModeDefault}
	store := &memoryCredentials{keys: map[openai.Dialect]string{}, err: errors.New("storage unavailable")}
	choice := setupChoice{dialect: openai.DialectOpenAI, model: "example", key: "new-key", persist: true}
	result := commitInteractiveConfig(context.Background(), cfg, s, store, choice, false, func(string) string { return "" })
	if result.err == nil || result.session != nil || result.cfg != nil {
		t.Fatal("failed switch published new state")
	}
	sessions, err := listSessions(context.Background(), dir, root)
	if err != nil || len(sessions) != 1 || sessions[0].id != s.id {
		t.Fatal("failed switch left a provisional session")
	}
	if s.file == nil {
		t.Fatal("previous session was closed")
	}
}

func TestF016_LogoutRecoversWithInvalidSettings(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "settings.json")
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	d := openai.DialectOpenAI
	store := &memoryCredentials{keys: map[openai.Dialect]string{d: "old-key", openai.DialectDeepSeek: "other-key"}}
	if err := logoutCredential(context.Background(), home, d, store, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "invalid" || store.keys[d] != "" || store.keys[openai.DialectDeepSeek] != "other-key" {
		t.Fatal("logout affected unrelated state")
	}
}

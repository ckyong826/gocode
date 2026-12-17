package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ckyong826/gocode/internal/provider/openai"
	sessionstore "github.com/ckyong826/gocode/internal/session"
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
	s, err := sessionstore.Create(dir, root)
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
	sessions, err := sessionstore.List(context.Background(), dir, root, terminalText)
	if err != nil || len(sessions) != 1 || sessions[0].ID != s.ID() {
		t.Fatal("failed switch left a provisional session")
	}
	if !s.IsOpen() {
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

type rollbackCredentials struct {
	memoryCredentials
	blockSettings func() error
}

func (m *rollbackCredentials) put(ctx context.Context, d openai.Dialect, key string) error {
	if err := m.memoryCredentials.put(ctx, d, key); err != nil {
		return err
	}
	if m.blockSettings != nil {
		block := m.blockSettings
		m.blockSettings = nil
		return block()
	}
	return nil
}

func TestF014_SetupRestoresCredentialOnSettingsFailure(t *testing.T) {
	home := t.TempDir()
	d := openai.DialectOpenAI
	store := &rollbackCredentials{
		memoryCredentials: memoryCredentials{keys: map[openai.Dialect]string{d: "old-key"}},
		blockSettings:     func() error { return os.Mkdir(filepath.Join(home, "settings.json"), 0700) },
	}
	choice := setupChoice{dialect: d, model: "example", key: "new-key", persist: true}
	if err := applySetup(context.Background(), home, store, choice); err == nil {
		t.Fatal("settings replacement unexpectedly succeeded")
	}
	if got := store.keys[d]; got != "old-key" {
		t.Fatal("previous credential not restored")
	}
}

type cancellingCredentials struct {
	memoryCredentials
	started chan struct{}
}

func (m *cancellingCredentials) get(ctx context.Context, _ openai.Dialect) (string, error) {
	close(m.started)
	<-ctx.Done()
	return "", ctx.Err()
}

func TestF017_CredentialLookupCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := &cancellingCredentials{started: make(chan struct{})}
	go func() {
		<-store.started
		cancel()
	}()
	cfg := config{dialect: openai.DialectOpenAI, model: "example"}
	choice := setupChoice{dialect: cfg.dialect, model: cfg.model, reuse: true}
	_, err := configuredChoice(ctx, cfg, choice, func(string) string { return "" }, store)
	if !errors.Is(err, context.Canceled) {
		t.Fatal("credential lookup lost caller cancellation")
	}
}

func TestF018_ConnectionProbeUsesOneBoundedRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer synthetic-key" {
			t.Error("incorrect authorization")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	p, err := openai.New(openai.Config{Dialect: openai.DialectOpenAI, Model: "example", APIKey: "synthetic-key", Endpoint: server.URL, MaxCompletionTokens: 128})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := probeConnection(context.Background(), p, &out); err != nil || requests.Load() != 1 || !strings.Contains(out.String(), "verified") {
		t.Fatal("connection probe failed")
	}
	if strings.Contains(out.String(), "synthetic-key") {
		t.Fatal("connection probe exposed credential")
	}
}

func TestF019_RestartResolvesStoredCredential(t *testing.T) {
	home := t.TempDir()
	d := openai.DialectDeepSeek
	store := &memoryCredentials{keys: map[openai.Dialect]string{}}
	choice := setupChoice{dialect: d, model: "example-model", key: "stored-key", persist: true}
	ctx := context.Background()
	if err := applySetup(ctx, home, store, choice); err != nil {
		t.Fatal(err)
	}
	env := func(name string) string {
		if name == "GOCODE_HOME" {
			return home
		}
		return ""
	}
	cfg, err := parseConfigWithCredentials([]string{"--cwd", home}, env, &bytes.Buffer{}, storeLookup(ctx, store))
	if err != nil || cfg.dialect != d || cfg.model != choice.model || cfg.key != choice.key {
		t.Fatal("restart did not restore stored configuration")
	}
}

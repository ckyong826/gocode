package client

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/ckyong826/gocode/internal/provider/openai"
)

func TestF001_CredentialPrecedence(t *testing.T) {
	calls := 0
	store := func(d openai.Dialect) (string, error) {
		calls++
		if d != openai.DialectDeepSeek {
			t.Fatal("wrong provider lookup")
		}
		return "stored-key", nil
	}
	env := func(name string) string {
		if name == "DEEPSEEK_API_KEY" {
			return "environment-key"
		}
		return ""
	}
	for _, tc := range []struct {
		name    string
		session string
		getenv  func(string) string
		want    string
		calls   int
	}{
		{"session", "session-key", env, "session-key", 0},
		{"environment", "", env, "environment-key", 0},
		{"stored", "", func(string) string { return "" }, "stored-key", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls = 0
			key, err := resolveCredential(openai.DialectDeepSeek, tc.session, tc.getenv, store)
			if err != nil || key != tc.want || calls != tc.calls {
				t.Fatal("credential precedence violated")
			}
		})
	}
}

func TestF002_CredentialFailuresArePrivate(t *testing.T) {
	empty := func(string) string { return "" }
	calls := 0
	store := func(openai.Dialect) (string, error) {
		calls++
		return "", errors.New("private-storage-diagnostic")
	}
	if key, err := resolveCredential("unknown", "", empty, store); key != "" || err == nil || calls != 0 {
		t.Fatal("unsupported provider consulted credential store")
	}
	if key, err := resolveCredential(openai.DialectOpenAI, "", empty, store); key != "" || err == nil || strings.Contains(err.Error(), "private-storage-diagnostic") {
		t.Fatal("credential store failure was not safely handled")
	}
	if key, err := resolveCredential(openai.DialectOpenAI, "bad\nkey", empty, store); key != "" || err == nil {
		t.Fatal("invalid explicit credential accepted")
	}
	if key, err := resolveCredential(openai.DialectOpenAI, "", empty, nil); key != "" || err == nil {
		t.Fatal("missing key accepted")
	}
}

func TestF003_ConfigUsesSelectedProviderCredential(t *testing.T) {
	home := t.TempDir()
	env := func(name string) string {
		if name == "GOCODE_HOME" {
			return home
		}
		return ""
	}
	cfg, err := parseConfigWithCredentials([]string{"--provider", "deepseek", "--cwd", home}, env, &bytes.Buffer{}, func(d openai.Dialect) (string, error) {
		if d != openai.DialectDeepSeek {
			t.Fatal("wrong provider lookup")
		}
		return "stored-key", nil
	})
	if err != nil || cfg.key != "stored-key" || cfg.model != "deepseek-flash" {
		t.Fatal("config did not use canonical credential resolver")
	}
}

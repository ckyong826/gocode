package openai_test

import (
	"testing"

	"github.com/ckyong826/gocode/internal/provider/openai"
)

func TestDialectCredentialResolution(t *testing.T) {
	get := func(name string) string {
		if name == "DEEPSEEK_API_KEY" {
			return "test-deepseek"
		}
		return ""
	}
	key, err := openai.DialectDeepSeek.ResolveAPIKey(get)
	if err != nil || key != "test-deepseek" {
		t.Fatal("wrong credential resolution")
	}
	for _, d := range []openai.Dialect{openai.DialectOpenAI, "unknown", ""} {
		if _, err := d.ResolveAPIKey(get); err == nil {
			t.Fatal("unexpected credential acceptance")
		}
	}
	if !openai.IsCredentialEnv("openai_api_key") || !openai.IsCredentialEnv("DEEPSEEK_API_KEY") || openai.IsCredentialEnv("PATH") {
		t.Fatal("wrong credential filtering")
	}
}

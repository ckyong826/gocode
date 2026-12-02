package openai

import (
	"errors"
	"strings"
)

// The adapter owns dialect identity and credential names. Callers own
// configuration precedence, model defaults and spending policies.
func (d Dialect) credentialEnv() (string, error) {
	switch d {
	case DialectOpenAI:
		return "OPENAI_API_KEY", nil
	case DialectDeepSeek:
		return "DEEPSEEK_API_KEY", nil
	default:
		return "", errors.New("unsupported Chat Completions dialect")
	}
}

func (d Dialect) ResolveAPIKey(getenv func(string) string) (string, error) {
	name, err := d.credentialEnv()
	if err != nil {
		return "", err
	}
	key := getenv(name)
	if strings.TrimSpace(key) == "" || strings.ContainsAny(key, "\r\n") {
		return "", errors.New(name + " is required and must be a valid credential")
	}
	return key, nil
}

func (d Dialect) SupportsThinking() bool { return d == DialectDeepSeek }

func IsCredentialEnv(name string) bool {
	for _, d := range []Dialect{DialectOpenAI, DialectDeepSeek} {
		key, _ := d.credentialEnv()
		if strings.EqualFold(name, key) {
			return true
		}
	}
	return false
}

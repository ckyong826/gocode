package client

import (
	"errors"

	"github.com/ckyong826/gocode/internal/provider/openai"
)

// The OS store is scoped to this account and provider, not the workspace.
// A missing entry returns an empty key with no error.
type credentialStore interface {
	get(openai.Dialect) (string, error)
	put(openai.Dialect, string) error
	remove(openai.Dialect) error
}

var errStoreUnavailable = errors.New("OS credential storage unavailable; use session-only credentials or environment variables")

func credentialTarget(d openai.Dialect) (string, error) {
	switch d {
	case openai.DialectOpenAI, openai.DialectDeepSeek:
		return "GoCode/" + string(d), nil
	default:
		return "", errors.New("unsupported provider")
	}
}

func validCredential(d openai.Dialect, key string) error {
	_, err := d.ResolveAPIKey(func(string) string { return key })
	return err
}

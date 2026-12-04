package client

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ckyong826/gocode/internal/provider/openai"
)

// The OS store is scoped to this account and provider, not the workspace.
// A missing entry returns an empty key with no error.
type credentialStore interface {
	get(context.Context, openai.Dialect) (string, error)
	put(context.Context, openai.Dialect, string) error
	remove(context.Context, openai.Dialect) error
}

var errStoreUnavailable = errors.New("OS credential storage unavailable; use session-only credentials or environment variables")

func credentialTarget(home string, d openai.Dialect) (string, error) {
	switch d {
	case openai.DialectOpenAI, openai.DialectDeepSeek:
		abs, err := filepath.Abs(home)
		if err != nil {
			return "", errors.New("invalid configuration directory")
		}
		if runtime.GOOS == "windows" {
			abs = strings.ToLower(abs)
		}
		return fmt.Sprintf("GoCode/%x/%s", sha256.Sum256([]byte(abs)), d), nil
	default:
		return "", errors.New("unsupported provider")
	}
}

func validCredential(d openai.Dialect, key string) error {
	_, err := d.ResolveAPIKey(func(string) string { return key })
	return err
}

// storeLookup binds the caller context to the canonical credential resolver.
func storeLookup(ctx context.Context, store credentialStore) credentialLookup {
	return func(d openai.Dialect) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		key, err := store.get(ctx, d)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return key, err
	}
}

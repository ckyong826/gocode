package client

import (
	"errors"

	"github.com/ckyong826/gocode/internal/provider/openai"
)

// credentialLookup is a trusted, provider-scoped credential source. It is
// called only when neither an explicit session key nor an environment key is
// present. The client owns precedence; the adapter owns dialect identity,
// environment names and credential validation.
type credentialLookup func(openai.Dialect) (string, error)

func resolveCredential(dialect openai.Dialect, sessionKey string, getenv func(string) string, lookup credentialLookup) (string, error) {
	var lookupErr error
	key, err := dialect.ResolveAPIKey(func(name string) string {
		if sessionKey != "" {
			return sessionKey
		}
		if value := getenv(name); value != "" {
			return value
		}
		if lookup != nil {
			value, err := lookup(dialect)
			lookupErr = err
			if err == nil {
				return value
			}
		}
		return ""
	})
	if lookupErr != nil {
		// Storage diagnostics may contain private OS or credential data.
		return "", errors.New("cannot retrieve saved provider credential; run gocode setup or use environment variables")
	}
	return key, err
}

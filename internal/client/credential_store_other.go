//go:build !windows && !linux

package client

import "github.com/ckyong826/gocode/internal/provider/openai"

type nativeCredentialStore struct{ home string }

func (nativeCredentialStore) get(openai.Dialect) (string, error) {
	return "", errStoreUnavailable
}

func (nativeCredentialStore) put(openai.Dialect, string) error { return errStoreUnavailable }
func (nativeCredentialStore) remove(openai.Dialect) error      { return errStoreUnavailable }

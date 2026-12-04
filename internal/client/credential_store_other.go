//go:build !windows && !linux

package client

import (
	"context"

	"github.com/ckyong826/gocode/internal/provider/openai"
)

type nativeCredentialStore struct{ home string }

func (nativeCredentialStore) get(context.Context, openai.Dialect) (string, error) {
	return "", errStoreUnavailable
}

func (nativeCredentialStore) put(context.Context, openai.Dialect, string) error { return errStoreUnavailable }
func (nativeCredentialStore) remove(context.Context, openai.Dialect) error      { return errStoreUnavailable }

package client

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ckyong826/gocode/internal/provider/openai"
)

type nativeCredentialStore struct{}

// secret-tool talks to Secret Service. No key is passed in argv, diagnostics,
// or the inherited child environment. Headless systems may lack a keyring.
func secretTool(d openai.Dialect, action, key string) (string, error) {
	target, err := credentialTarget(d)
	if err != nil {
		return "", err
	}
	path, err := exec.LookPath("secret-tool")
	if err != nil || os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return "", errStoreUnavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	args := []string{action}
	if action == "store" {
		args = append(args, "--label=GoCode "+string(d))
	}
	args = append(args, "application", "gocode", "account", target)
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = childEnvironment(os.Environ())
	if action == "store" {
		cmd.Stdin = strings.NewReader(key)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	defer clear(out)
	if err != nil {
		var exit *exec.ExitError
		if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1 && stderr.Len() == 0 && action != "store" {
			return "", nil // no matching entry
		}
		return "", errStoreUnavailable
	}
	if action == "lookup" {
		return strings.TrimSuffix(string(out), "\n"), nil
	}
	return "", nil
}

func (nativeCredentialStore) get(d openai.Dialect) (string, error) {
	return secretTool(d, "lookup", "")
}

func (nativeCredentialStore) put(d openai.Dialect, key string) error {
	if err := validCredential(d, key); err != nil {
		return err
	}
	_, err := secretTool(d, "store", key)
	return err
}

func (nativeCredentialStore) remove(d openai.Dialect) error {
	_, err := secretTool(d, "clear", "")
	return err
}

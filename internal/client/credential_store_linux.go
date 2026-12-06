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

type nativeCredentialStore struct{ home string }

// secret-tool talks to Secret Service. No key is passed in argv, diagnostics,
// or the inherited child environment. Headless systems may lack a keyring.
func (s nativeCredentialStore) secretTool(ctx context.Context, d openai.Dialect, action, key string) (string, error) {
	target, err := credentialTarget(s.home, d)
	if err != nil {
		return "", err
	}
	path, err := exec.LookPath("secret-tool")
	if err != nil || os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return "", errStoreUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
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
	var stdout, stderr limitedSecretOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	out := stdout.Bytes()
	defer clear(out)
	defer clear(stderr.Bytes())
	if stdout.exceeded || stderr.exceeded {
		return "", errStoreUnavailable
	}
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

func (s nativeCredentialStore) get(ctx context.Context, d openai.Dialect) (string, error) {
	return s.secretTool(ctx, d, "lookup", "")
}

func (s nativeCredentialStore) put(ctx context.Context, d openai.Dialect, key string) error {
	if err := validCredential(d, key); err != nil {
		return err
	}
	_, err := s.secretTool(ctx, d, "store", key)
	return err
}

func (s nativeCredentialStore) remove(ctx context.Context, d openai.Dialect) error {
	_, err := s.secretTool(ctx, d, "clear", "")
	return err
}

type limitedSecretOutput struct {
	buf      bytes.Buffer
	exceeded bool
}

func (b *limitedSecretOutput) Bytes() []byte { return b.buf.Bytes() }
func (b *limitedSecretOutput) Len() int      { return b.buf.Len() }

func (b *limitedSecretOutput) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 4096 {
		b.exceeded = true
		return 0, errStoreUnavailable
	}
	return b.buf.Write(p)
}

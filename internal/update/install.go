package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ckyong826/gocode/scripts"
)

// Update is explicit user approval. The embedded, reviewed installer is reused
// rather than downloading and executing an unverified installer script.
func Update(ctx context.Context, current string, out, diagnostics io.Writer) error {
	changed, err := perform(ctx, current, latest, func(ctx context.Context, tag string) error {
		return installRelease(ctx, tag, out, diagnostics)
	})
	if err != nil {
		return err
	}
	if !changed {
		_, err = fmt.Fprintln(out, "Already on the latest stable version (or newer).")
	}
	return err
}

func installRelease(ctx context.Context, tag string, out, diagnostics io.Writer) error {
	if !stable.MatchString(tag) || runtime.GOARCH != "amd64" {
		return errors.New("unsupported release or architecture")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return installReleaseAt(ctx, tag, exe, home, os.Getenv("LOCALAPPDATA"), os.Getenv("SystemRoot"), "", out, diagnostics)
}

// installReleaseAt shares the real installer transaction with deterministic
// integration tests. Production always uses the native path and hosted assets.
func installReleaseAt(ctx context.Context, tag, exe, home, localAppData, systemRoot, assets string, out, diagnostics io.Writer) error {
	if !stable.MatchString(tag) || runtime.GOARCH != "amd64" {
		return errors.New("unsupported release or architecture")
	}
	var dest, shell, script, filename string
	var args []string
	switch runtime.GOOS {
	case "linux":
		dest, shell, script, filename = filepath.Join(home, ".local", "bin"), "/bin/bash", scripts.LinuxInstaller, "install.sh"
	case "windows":
		if localAppData == "" || systemRoot == "" {
			return errors.New("missing Windows installation environment")
		}
		dest = filepath.Join(localAppData, "GoCode", "bin")
		shell = filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		script, filename = scripts.WindowsInstaller, "install.ps1"
	default:
		return errors.New("unsupported update platform")
	}
	expected := filepath.Join(dest, "gocode")
	if runtime.GOOS == "windows" {
		expected += ".exe"
	}
	if filepath.Clean(exe) != filepath.Clean(expected) && !(runtime.GOOS == "windows" && strings.EqualFold(exe, expected)) {
		return errors.New("update requires the default native installation; reinstall manually for a custom location")
	}
	info, err := os.Lstat(expected)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("installed executable is not a regular file")
	}
	dir, err := os.MkdirTemp("", "gocode-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, []byte(script), 0600); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		args = []string{"-NoProfile", "-NonInteractive", "-File", path, "-Version", tag, "-InstallDirectory", dest, "-NoPath", "-OnlyNewer"}
	} else {
		args = []string{path, tag, "--only-newer"}
	}
	if assets != "" && runtime.GOOS == "windows" {
		args = append(args, "-ReleaseDirectory", assets)
	}
	cmd := installerCommand(ctx, shell, args...)
	cmd.Dir = dir
	// Do not pass provider credentials or test asset overrides to installers.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "OPENAI_API_KEY", "DEEPSEEK_API_KEY", "GOCODE_RELEASE_DIR", "GOCODE_INSTALL_DIR", "BASH_ENV", "ENV":
			continue
		case "PSMODULEPATH":
			if runtime.GOOS == "windows" {
				continue
			}
		}
		cmd.Env = append(cmd.Env, entry)
	}
	if runtime.GOOS == "windows" {
		// PowerShell 7's module path is not compatible with Windows
		// PowerShell 5.1. Use the native system modules, not inherited
		// third-party modules, for this explicitly selected executable.
		cmd.Env = append(cmd.Env, "PSModulePath="+filepath.Join(filepath.Dir(shell), "Modules"))
	} else {
		cmd.Env = append(cmd.Env, "GOCODE_INSTALL_DIR="+dest)
		if assets != "" {
			cmd.Env = append(cmd.Env, "GOCODE_RELEASE_DIR="+assets)
		}
	}
	cmd.Stdout, cmd.Stderr = out, diagnostics
	// Cancellation is honored until the installer starts. On Windows the
	// installer must finish its replacement/rollback transaction once begun.
	if err := ctx.Err(); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		fmt.Fprintln(diagnostics, "Windows update: finishing installation safely even if interrupted.")
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("installer failed; close other GoCode processes and retry or reinstall manually: %w", err)
	}
	return nil
}

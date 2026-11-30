package tool

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const maxShellOutput = 32 << 10

// ShellConfig is trusted client configuration, never model-supplied.
// PrefixArgs precede the command as a single final argument.
type ShellConfig struct {
	Executable string
	PrefixArgs []string
	Timeout    time.Duration
}

type shellTool struct {
	workspace workspace
	config    ShellConfig
}

func newShell(w workspace, cfg ShellConfig) (shellTool, error) {
	if cfg.Executable == "" {
		if len(cfg.PrefixArgs) != 0 {
			return shellTool{}, errors.New("custom shell arguments require an executable")
		}
		if runtime.GOOS == "windows" {
			cfg.Executable = "powershell.exe"
			cfg.PrefixArgs = []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command"}
		} else {
			cfg.Executable = "bash"
			cfg.PrefixArgs = []string{"-c"}
		}
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 60 * time.Second
	}
	if cfg.Timeout < 0 || cfg.Timeout > 5*time.Minute {
		return shellTool{}, errors.New("invalid shell timeout")
	}
	cfg.PrefixArgs = slices.Clone(cfg.PrefixArgs)
	return shellTool{workspace: w, config: cfg}, nil
}

type cappedOutput struct {
	data      []byte
	truncated bool
}

func (b *cappedOutput) Write(p []byte) (int, error) {
	n := min(len(p), maxShellOutput-len(b.data))
	b.data = append(b.data, p[:n]...)
	b.truncated = b.truncated || n < len(p)
	return len(p), nil
}

// reportedFailure is a trusted tool outcome safe to return to the model.
// Shell output may contain secrets and must not enter metadata-only traces.
type reportedFailure string

func (e reportedFailure) Error() string { return string(e) }

func (s shellTool) prepare(a Arguments) (Operation, error) {
	if err := a.CheckFields("command"); err != nil {
		return nil, err
	}
	command, err := a.RequiredString("command")
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (string, error) {
		root, err := filepath.EvalSymlinks(s.workspace.root)
		if err != nil || !samePath(root, s.workspace.root) {
			return "", errWorkspace
		}
		runCtx, cancel := context.WithTimeout(ctx, s.config.Timeout)
		defer cancel()
		args := append(slices.Clone(s.config.PrefixArgs), command)
		cmd := exec.CommandContext(runCtx, s.config.Executable, args...)
		cmd.Dir = root
		cmd.WaitDelay = time.Second
		configureProcess(cmd)
		var stdout, stderr cappedOutput
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err = cmd.Run()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		exit := -1
		if cmd.ProcessState != nil {
			exit = cmd.ProcessState.ExitCode()
		}
		result := struct {
			Stdout    string `json:"stdout"`
			Stderr    string `json:"stderr"`
			ExitCode  int    `json:"exit_code"`
			Truncated bool   `json:"truncated"`
			TimedOut  bool   `json:"timed_out"`
		}{
			Stdout:    strings.ToValidUTF8(string(stdout.data), "�"),
			Stderr:    strings.ToValidUTF8(string(stderr.data), "�"),
			ExitCode:  exit,
			Truncated: stdout.truncated || stderr.truncated,
			TimedOut:  errors.Is(runCtx.Err(), context.DeadlineExceeded),
		}
		data, marshalErr := json.Marshal(result)
		if marshalErr != nil {
			return "", errors.New("cannot encode shell result")
		}
		if err != nil || result.TimedOut {
			return "", reportedFailure(data)
		}
		return string(data), nil
	}, nil
}

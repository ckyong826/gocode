package tool

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const maxShellOutput = 32 << 10

// ShellConfig is trusted client configuration, never model-supplied.
// PrefixArgs precede the command as a single final argument.
type ShellConfig struct {
	Executable string
	PrefixArgs []string
	Timeout    time.Duration
	Env        []string // Nil inherits the parent environment; otherwise explicit child environment.
	// Run is an optional trusted execution backend; it replaces local process launch.
	// A nil error means a command exit (including nonzero); -1 means no exit code.
	Run func(context.Context, string, io.Writer, io.Writer) (int, error)
}

type shellTool struct {
	workspace workspace
	config    ShellConfig
}

func newShell(w workspace, cfg ShellConfig) (shellTool, error) {
	if cfg.Run != nil && (cfg.Executable != "" || len(cfg.PrefixArgs) != 0 || cfg.Env != nil) {
		return shellTool{}, errors.New("custom shell backend conflicts with local process configuration")
	}
	if cfg.Run == nil && cfg.Executable == "" {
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
	cfg.Env = slices.Clone(cfg.Env)
	return shellTool{workspace: w, config: cfg}, nil
}

// ShellResult is the canonical structured shell outcome, shared with clients.
type ShellResult struct {
	Stdout    string  `json:"stdout"`
	Stderr    string  `json:"stderr"`
	ExitCode  int     `json:"exit_code"`
	Truncated bool    `json:"truncated"`
	TimedOut  bool    `json:"timed_out"`
	Failure   Failure `json:"failure,omitempty"`
}

type cappedOutput struct {
	data      []byte
	truncated bool
	delivered int
	report    func(string)
}

func (b *cappedOutput) Write(p []byte) (int, error) {
	n := min(len(p), maxShellOutput-len(b.data))
	b.data = append(b.data, p[:n]...)
	b.truncated = b.truncated || n < len(p)
	b.flush(false)
	return len(p), nil
}

func (s shellTool) prepare(a Arguments) (Operation, error) {
	if err := a.CheckFields("command"); err != nil {
		return nil, err
	}
	command, err := a.RequiredString("command")
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (Outcome, error) {
		root, err := filepath.EvalSymlinks(s.workspace.root)
		if err != nil || !samePath(root, s.workspace.root) {
			return Outcome{}, errWorkspace
		}
		runCtx, cancel := context.WithTimeout(ctx, s.config.Timeout)
		defer cancel()
		var stdout, stderr cappedOutput
		if sink, ok := ctx.Value(outputSinkKey{}).(func(context.Context, string, string)); ok {
			var mu sync.Mutex
			report := func(stream string) func(string) {
				return func(text string) {
					mu.Lock()
					defer mu.Unlock()
					if runCtx.Err() == nil {
						sink(runCtx, stream, text)
					}
				}
			}
			stdout.report, stderr.report = report("stdout"), report("stderr")
		}
		exit := -1
		hasExit := false
		if s.config.Run != nil {
			exit, err = s.config.Run(runCtx, command, &stdout, &stderr)
			hasExit = exit >= 0
			if err == nil && exit < 0 {
				err = errors.New("shell backend returned invalid exit status")
			}
		} else {
			args := append(slices.Clone(s.config.PrefixArgs), command)
			cmd := exec.CommandContext(runCtx, s.config.Executable, args...)
			cmd.Dir, cmd.Env, cmd.WaitDelay = root, s.config.Env, time.Second
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err = runProcess(runCtx, cmd)
			if cmd.ProcessState != nil {
				exit = cmd.ProcessState.ExitCode()
				hasExit = true
			}
		}
		stdout.flush(true)
		stderr.flush(true)
		result := ShellResult{
			Stdout:    strings.ToValidUTF8(string(stdout.data), "�"),
			Stderr:    strings.ToValidUTF8(string(stderr.data), "�"),
			ExitCode:  exit,
			Truncated: stdout.truncated || stderr.truncated,
			TimedOut:  errors.Is(runCtx.Err(), context.DeadlineExceeded),
		}
		var exitErr *exec.ExitError
		switch {
		case ctx.Err() != nil:
			result.Failure = FailureCancelled
		case result.TimedOut:
			result.Failure = FailureTimeout
		case err != nil && !hasExit:
			result.Failure = FailureLaunch
		case errors.As(err, &exitErr) || (err == nil && exit != 0):
			result.Failure = FailureExit
		case err != nil:
			result.Failure = FailureIO
		}
		data, marshalErr := json.Marshal(result)
		if marshalErr != nil {
			return Outcome{}, errors.New("cannot encode shell result")
		}
		outcome := success(string(data))
		if hasExit {
			outcome.ExitCode = &exit
		}
		if result.Failure != "" {
			outcome.Status, outcome.Failure = StatusFailed, result.Failure
		}
		return outcome, nil
	}, nil
}

func (b *cappedOutput) flush(final bool) {
	if b.report == nil {
		return
	}
	end := b.delivered
	for end < len(b.data) {
		if !final && !utf8.FullRune(b.data[end:]) {
			break
		}
		_, size := utf8.DecodeRune(b.data[end:])
		end += size
	}
	if end > b.delivered {
		b.report(strings.ToValidUTF8(string(b.data[b.delivered:end]), "�"))
		b.delivered = end
	}
}

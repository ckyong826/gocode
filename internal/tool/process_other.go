//go:build !linux && !windows

package tool

import (
	"context"
	"os/exec"
)

// CommandContext cancels the direct process. Descendant cleanup on other platforms is
// not guaranteed by this implementation; document that limitation.
func runProcess(_ context.Context, cmd *exec.Cmd) error { return cmd.Run() }

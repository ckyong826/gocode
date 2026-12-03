//go:build !windows

package update

import (
	"context"
	"os/exec"
)

// Linux replaces the staged executable atomically and retains cancellation.
func installerCommand(ctx context.Context, shell string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, shell, args...)
}

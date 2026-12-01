//go:build !linux && !windows

package tool

import "os/exec"

// CommandContext cancels the direct process. Descendant cleanup on other platforms is
// not guaranteed by this implementation; document that limitation.
func runProcess(cmd *exec.Cmd) error { return cmd.Run() }

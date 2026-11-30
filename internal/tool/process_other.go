//go:build !linux

package tool

import "os/exec"

// CommandContext cancels the direct process. Windows descendant cleanup is
// not guaranteed by this implementation; document that limitation.
func runProcess(cmd *exec.Cmd) error { return cmd.Run() }

//go:build !linux

package tool

import "os/exec"

// CommandContext cancels the direct process. Windows descendant cleanup is
// not guaranteed by this implementation; document that limitation.
func configureProcess(_ *exec.Cmd) {}

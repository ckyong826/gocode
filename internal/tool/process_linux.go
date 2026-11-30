//go:build linux

package tool

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// Cancel the process group, not only the initial shell. Descendants that
// deliberately escape the group are not contained.
func configureProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
}

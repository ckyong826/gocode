package update

import (
	"context"
	"os/exec"
	"syscall"
)

// Windows can require a rename/install/restore sequence for a running image.
// Do not terminate the installer halfway through that transaction on Ctrl+C.
// A separate console process group also disables inherited Ctrl+C events.
func installerCommand(_ context.Context, shell string, args ...string) *exec.Cmd {
	cmd := exec.Command(shell, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
	return cmd
}

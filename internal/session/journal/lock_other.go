//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package journal

import (
	"errors"
	"os"
)

func lockJournalFile(*os.File) error {
	return errors.New("journal file locking unsupported on this platform")
}

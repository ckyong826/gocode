package journal

import (
	"errors"
	"os"
)

var errJournalInUse = errors.New("journal is in use")

// LockPath acquires a nonblocking OS lock that lasts until the returned handle closes.
func LockPath(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if !privatePath(path, false) {
		return nil, errors.Join(errors.New("lock file is not private and regular"), f.Close())
	}
	if err := lockJournalFile(f); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

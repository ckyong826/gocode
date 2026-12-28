package session

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/ckyong826/gocode/internal/session/journal"
)

const sessionLockMarker = "gocode-owned-session-lock-v2\n"

func acquireSessionLock(path string) (_ *os.File, err error) {
	owner, err := journal.LockPath(path + ".owner")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, owner.Close())
		}
	}()

	if info, statErr := os.Lstat(path); statErr == nil {
		// Older clients use empty lock files without an OS owner lock.
		if !info.Mode().IsRegular() || !privateMode(info) || info.Size() != int64(len(sessionLockMarker)) {
			return nil, errors.New("legacy session lock cannot be verified")
		}
		content, err := os.ReadFile(path)
		if err != nil || string(content) != sessionLockMarker {
			return nil, errors.New("session lock owner cannot be verified")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}

	staged, err := os.CreateTemp(filepath.Dir(path), ".session-owner-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(staged.Name())
	_, err = staged.WriteString(sessionLockMarker)
	if err == nil {
		err = staged.Sync()
	}
	if err := errors.Join(err, staged.Close()); err != nil {
		return nil, err
	}
	if err := journal.PublishStaged(staged.Name(), path); err != nil {
		return nil, err
	}
	return owner, nil
}

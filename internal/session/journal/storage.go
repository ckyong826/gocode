package journal

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxRootStorage int64 = 512 << 20
const durableOutcomeReserve = reservedOutcomeArtifactBytes + 2*outcomeRecordReserve
const reservationSeparator = ".reserve-"

func (j *Journal) lockStorage() (*os.File, error) {
	path := filepath.Join(filepath.Dir(j.file.Name()), ".journal-storage.lock")
	deadline := time.Now().Add(2 * time.Second)
	for {
		lock, err := LockPath(path)
		if err == nil || !errors.Is(err, errJournalInUse) || !time.Now().Before(deadline) {
			return lock, err
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (j *Journal) storageRemaining(emergency bool, ownReservation string) (int64, error) {
	dir := filepath.Dir(j.file.Name())
	files, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	remaining := maxRootStorage
	if !emergency {
		remaining -= cleanupReserve
	}
	for _, entry := range files {
		switch {
		case isReservationName(entry.Name()):
			if entry.Name() != filepath.Base(ownReservation) {
				remaining -= min(remaining, durableOutcomeReserve)
			}
		case strings.HasSuffix(entry.Name(), ".jsonl"):
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				return 0, errors.New("invalid file in journal storage")
			}
			remaining -= min(remaining, info.Size())
		case strings.HasSuffix(entry.Name(), ".jsonl.artifacts"):
			n, err := artifactBytes(filepath.Join(dir, entry.Name()))
			if err != nil {
				return 0, err
			}
			remaining -= min(remaining, n)
		}
	}
	return remaining, nil
}

func isReservationName(name string) bool {
	base, suffix, ok := strings.Cut(name, reservationSeparator)
	digest, err := hex.DecodeString(suffix)
	return ok && strings.HasSuffix(base, ".jsonl") && err == nil && len(digest) == sha256.Size
}

func (j *Journal) reservationPath(operationID string) string {
	return fmt.Sprintf("%s%s%x", j.path, reservationSeparator, sha256.Sum256([]byte(operationID)))
}

func saveReservation(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return SyncDirectory(filepath.Dir(path))
}

func releaseReservation(path string) error {
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return SyncDirectory(filepath.Dir(path))
}

func (j *Journal) reconcileReservations() (err error) {
	wanted := make(map[string]bool)
	for id, state := range j.operations {
		if state.kind == KindStart {
			wanted[j.reservationPath(id)] = true
		}
	}
	dir := filepath.Dir(j.path)
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	prefix := filepath.Base(j.path) + reservationSeparator
	lock, err := j.lockStorage()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	for _, entry := range files {
		if !strings.HasPrefix(entry.Name(), prefix) || !isReservationName(entry.Name()) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if !privatePath(path, false) {
			return errors.New("invalid journal storage reservation")
		}
		if wanted[path] {
			delete(wanted, path)
		} else if err := releaseReservation(path); err != nil {
			return err
		}
	}
	for path := range wanted {
		if err := saveReservation(path); err != nil {
			return err
		}
	}
	return nil
}

package journal

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type repairIntent struct {
	ID string `json:"id"`
	Recovery
}

func (j *Journal) resumeTailRepair(offset, size int64, torn bool) error {
	path := j.path + ".repair"
	logicalOffset := j.segments[len(j.segments)-1].start + offset
	intent, err := readRepairIntent(path)
	if errors.Is(err, os.ErrNotExist) {
		if !torn {
			return nil
		}
		if size <= offset {
			return errors.New("journal size changed during recovery")
		}
		intent = repairIntent{ID: "recovery-" + rand.Text(), Recovery: Recovery{
			TruncatedBytes: size - offset, LastValidOffset: logicalOffset,
		}}
		if err := saveRepairIntent(path, intent); err != nil {
			return fmt.Errorf("save journal repair intent: %w", err)
		}
	} else if err != nil {
		return err
	}

	if _, exists := j.recordOffsets[intent.ID]; exists {
		record, err := j.lookupRecord(intent.ID)
		if err != nil || torn || record.Recovery == nil || *record.Recovery != intent.Recovery {
			return errors.New("journal repair intent conflicts with its outcome")
		}
	} else {
		if logicalOffset != intent.LastValidOffset {
			return errors.New("journal repair position has changed")
		}
		if torn {
			if err := j.file.Truncate(offset); err != nil {
				return fmt.Errorf("trim journal tail: %w", err)
			}
		}
		if err := j.file.Sync(); err != nil {
			return fmt.Errorf("sync journal repair: %w", err)
		}
		if err := j.Append(Record{
			FormatVersion: 2, RecordID: intent.ID, Kind: KindRecovery, Recovery: &intent.Recovery,
		}); err != nil {
			return fmt.Errorf("save journal recovery: %w", err)
		}
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return SyncDirectory(filepath.Dir(path))
}

func readRepairIntent(path string) (repairIntent, error) {
	var r repairIntent
	info, err := os.Lstat(path)
	if err != nil {
		return r, err
	}
	if info.Size() > 256 || !privatePath(path, false) {
		return r, errors.New("invalid journal repair intent file")
	}
	f, err := os.Open(path)
	if err != nil {
		return r, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 257))
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil || len(r.ID) == 0 || len(r.ID) > maxPortableID ||
		r.TruncatedBytes <= 0 || r.LastValidOffset < 0 {
		return repairIntent{}, errors.New("invalid journal repair intent")
	}
	return r, nil
}

func saveRepairIntent(path string, r repairIntent) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".journal-repair-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(r)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := PublishStaged(f.Name(), path); err != nil {
		return err
	}
	return SyncDirectory(filepath.Dir(path))
}

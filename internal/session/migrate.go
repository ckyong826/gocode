package session

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ckyong826/gocode/internal/session/journal"
)

const migrationChunkBytes = 512 << 10
const maxMigrationBytes = 128 << 20

// MigrateV1 publishes a separate v2 snapshot without changing the v1 log.
func MigrateV1(dir, root, id string) (path string, err error) {
	legacy, err := openSessionFile(dir, root, id, false, true)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, legacy.Close()) }()
	data, err := io.ReadAll(io.LimitReader(legacy.file, maxSessionBytes+1))
	if err != nil || len(data) > maxSessionBytes {
		return "", errors.New("v1 session unreadable or too large")
	}
	source := fmt.Sprintf("%x", sha256.Sum256(data))
	destination := filepath.Join(dir, id+".migrated.journal.jsonl")
	mapping := filepath.Join(dir, id+".v2map")
	if existing, err := readMigrationMap(mapping); err == nil {
		fields := strings.Fields(string(existing))
		if len(fields) != 2 || fields[0] != source {
			return "", errors.New("migration map does not match the v1 snapshot")
		}
		if err := verifyMigration(destination, fields[1]); err != nil {
			return "", err
		}
		return destination, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	staging, err := os.MkdirTemp(dir, ".v2-migration-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	staged := filepath.Join(staging, "journal.jsonl")
	j, err := journal.Create(staged)
	if err != nil {
		return "", err
	}
	agentID := id + ":main"
	taskID := id + ":legacy"
	unknown := false
	pending := false
	end, scanErr := legacy.replay(data, func(line int, old sessionRecord, raw []byte) error {
		switch old.Kind {
		case "begin":
			unknown = unknown || pending
			pending = true
			taskID = fmt.Sprintf("%s:legacy:%d", id, line)
			// The archive still retains oversized legacy prompts in bounded chunks.
			if len(raw) <= 7<<20 {
				if err := j.Append(journal.Record{
					FormatVersion: 2, RecordID: taskID + ":input", SessionID: id,
					TaskID: taskID, AgentID: agentID, Kind: journal.KindAcceptedInput,
					Input: &journal.Input{Text: old.Prompt},
				}); err != nil {
					return err
				}
			}
		case "abort":
			unknown, pending = true, false
		case "complete":
			pending = false
		}
		for part := 1; len(raw) > 0; part++ {
			n := min(len(raw), migrationChunkBytes)
			if err := j.Append(journal.Record{
				FormatVersion: 2, RecordID: fmt.Sprintf("%s:legacy:%d:%d", id, line, part),
				SessionID: id, TaskID: taskID, AgentID: agentID, Kind: journal.KindLegacy,
				Legacy: &journal.Legacy{Line: line, Part: part, Data: raw[:n]},
			}); err != nil {
				return err
			}
			raw = raw[n:]
		}
		return nil
	})
	if scanErr == nil {
		scanErr = j.Append(journal.Record{
			FormatVersion: 2, RecordID: id + ":migration", SessionID: id,
			TaskID: taskID, AgentID: agentID, Kind: journal.KindLegacy,
			Legacy: &journal.Legacy{
				SourceDigest: source, TornBytes: len(data) - end,
				UnknownEffects: unknown || pending || legacy.interrupted,
			},
		})
	}
	if err := errors.Join(scanErr, j.Close()); err != nil {
		return "", err
	}
	digest, err := migrationDigest(staged)
	if err != nil {
		return "", err
	}
	if err := verifyMigration(staged, digest); err != nil {
		return "", err
	}
	parts, err := journal.SegmentPaths(staged)
	if err != nil {
		return "", err
	}
	for i, part := range parts {
		target := destination + strings.TrimPrefix(part, staged)
		if err := publishMigrationFile(part, target); err != nil {
			return "", err
		}
		if i != 0 {
			if err := publishMigrationFile(part+".ref", target+".ref"); err != nil {
				return "", err
			}
		}
	}
	if err := verifyMigration(destination, digest); err != nil {
		return "", err
	}
	if err := journal.SyncDirectory(dir); err != nil {
		return "", err
	}
	mapFile, err := os.OpenFile(filepath.Join(staging, "mapping"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, err = fmt.Fprintln(mapFile, source, digest)
	if err == nil {
		err = mapFile.Sync()
	}
	if err := errors.Join(err, mapFile.Close()); err != nil {
		return "", err
	}
	if err := journal.PublishStaged(mapFile.Name(), mapping); err != nil {
		return "", err
	}
	return destination, journal.SyncDirectory(dir)
}

func readMigrationMap(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !privateMode(info) || info.Size() > 256 {
		return nil, errors.New("invalid migration map")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 257))
}

func migrationDigest(path string) (string, error) {
	parts, err := journal.SegmentPaths(path)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	var total int64
	for _, part := range parts {
		n, err := copyMigrationFile(hash, part, maxMigrationBytes-total)
		if err != nil {
			return "", err
		}
		total += n
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func copyMigrationFile(w io.Writer, path string, limit int64) (int64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() || !privateMode(info) || info.Size() > limit {
		return 0, errors.New("invalid migration journal")
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := io.Copy(w, io.LimitReader(f, limit+1))
	if err != nil || n > limit {
		return 0, errors.New("migration journal unreadable or too large")
	}
	return n, nil
}

func publishMigrationFile(source, target string) error {
	if err := journal.PublishStaged(source, target); !errors.Is(err, os.ErrExist) {
		return err
	}
	a, b := sha256.New(), sha256.New()
	if _, err := copyMigrationFile(a, source, maxMigrationBytes); err != nil {
		return err
	}
	if _, err := copyMigrationFile(b, target, maxMigrationBytes); err != nil {
		return err
	}
	if string(a.Sum(nil)) != string(b.Sum(nil)) {
		return errors.New("published migration file differs from staged snapshot")
	}
	return nil
}

func verifyMigration(path, digest string) error {
	actual, err := migrationDigest(path)
	if err != nil {
		return err
	}
	if actual != digest {
		return errors.New("migration journal does not match the verified snapshot")
	}
	return journal.Verify(path)
}

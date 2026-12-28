package journal

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const maxArtifactBytes = 16 << 20
const maxArtifactTotal = 256 << 20

// Shell output is capped before JSON encoding, which can expand control bytes.
const reservedOutcomeArtifactBytes = 512 << 10

var ErrArtifactExpired = errors.New("journal artifact has expired")

func validateArtifactID(artifactID string) error {
	id, err := hex.DecodeString(artifactID)
	if err != nil || len(id) != sha256.Size || hex.EncodeToString(id) != artifactID {
		return errors.New("invalid journal artifact reference")
	}
	return nil
}

func validateArtifactIDAndSize(artifactID string, size int64) error {
	if err := validateArtifactID(artifactID); err != nil {
		return err
	}
	if size < 1 || size > maxArtifactBytes {
		return errors.New("invalid journal artifact reference")
	}
	return nil
}

func validateArtifactRef(out Outcome) error {
	if out.ArtifactID == "" && out.ArtifactBytes == 0 {
		return nil
	}
	return validateArtifactIDAndSize(out.ArtifactID, out.ArtifactBytes)
}

// AppendOutcome syncs private tool output before publishing its outcome record.
func (j *Journal) AppendOutcome(r Record, data []byte) (err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.blocked {
		return errJournalBlocked
	}
	if j.file == nil {
		return os.ErrClosed
	}
	lock, err := j.lockStorage()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	if (r.Kind != KindOutcome && r.Kind != KindToolResult) || r.Outcome == nil {
		return errors.New("artifact requires an outcome record")
	}
	if len(data) > reservedOutcomeArtifactBytes {
		return errors.New("tool output exceeds its reserved artifact size")
	}
	if err := j.validateNextRecord(r); err != nil {
		return err
	}
	if len(data) > 0 {
		var reservation string
		if r.Kind == KindOutcome {
			reservation = j.reservationPath(r.OperationID)
		}
		id, err := j.writeArtifact(data, reservation)
		if err != nil {
			return err
		}
		out := *r.Outcome
		out.ArtifactID, out.ArtifactBytes = id, int64(len(data))
		r.Outcome = &out
	}
	return j.appendLocked(r)
}

// StoreArtifact durably persists private data up to 16 MiB under aggregate quotas.
func (j *Journal) StoreArtifact(data []byte) (id string, size int64, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.blocked {
		return "", 0, errJournalBlocked
	}
	if j.file == nil {
		return "", 0, os.ErrClosed
	}
	if len(data) == 0 {
		return "", 0, errors.New("journal artifact data must be nonempty")
	}
	lock, err := j.lockStorage()
	if err != nil {
		return "", 0, err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	id, err = j.writeArtifact(data, "")
	if err != nil {
		return "", 0, err
	}
	return id, int64(len(data)), nil
}

// AppendProjectionCommit durably writes the projection snapshot artifact before
// publishing its atomic projection commit record.
func (j *Journal) AppendProjectionCommit(r Record, snapshotData []byte) (err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.blocked {
		return errJournalBlocked
	}
	if j.file == nil {
		return os.ErrClosed
	}
	if r.Kind != KindProjectionCommit || r.ProjectionCommit == nil {
		return errors.New("projection commit record required")
	}
	if len(snapshotData) == 0 {
		return errors.New("projection snapshot data must be nonempty")
	}
	lock, err := j.lockStorage()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	id, err := j.writeArtifact(snapshotData, "")
	if err != nil {
		return err
	}
	commit := *r.ProjectionCommit
	commit.ArtifactID, commit.ArtifactBytes = id, int64(len(snapshotData))
	r.ProjectionCommit = &commit
	return j.appendLocked(r)
}

func (j *Journal) writeArtifact(data []byte, reservation string) (string, error) {
	if len(data) > maxArtifactBytes {
		return "", errors.New("journal artifact exceeds size limit")
	}
	dir := j.path + ".artifacts"
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if !privatePath(dir, true) {
		return "", errors.New("journal artifact directory is not private")
	}
	if err := SyncDirectory(filepath.Dir(dir)); err != nil {
		return "", err
	}
	id := fmt.Sprintf("%x", sha256.Sum256(data))
	path := filepath.Join(dir, id)
	if _, err := os.Lstat(path); err == nil {
		if err := j.verifyArtifact(Outcome{ArtifactID: id, ArtifactBytes: int64(len(data))}); err != nil {
			return "", err
		}
		// A previous publication may have failed to sync the directory.
		return id, SyncDirectory(dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	total, err := artifactBytes(dir)
	if err != nil {
		return "", err
	}
	reserved := j.pendingStarts * reservedOutcomeArtifactBytes
	if reservation != "" {
		reserved -= reservedOutcomeArtifactBytes
	}
	if int64(len(data)) > maxArtifactTotal-total-reserved {
		return "", errors.New("journal artifact quota exceeded")
	}
	remaining, err := j.storageRemaining(false, reservation)
	if err != nil {
		return "", err
	}
	if int64(len(data))+outcomeRecordReserve > remaining {
		return "", errors.New("journal storage quota exceeded")
	}
	f, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	if err := PublishStaged(f.Name(), path); err != nil {
		return "", err
	}
	return id, SyncDirectory(dir)
}

func (j *Journal) reserveOutcomeArtifact() error {
	dir := j.path + ".artifacts"
	total, err := artifactBytes(dir)
	if err != nil {
		return err
	}
	if (j.pendingStarts+1)*reservedOutcomeArtifactBytes > maxArtifactTotal-total {
		return errors.New("journal artifact quota cannot reserve an outcome")
	}
	return nil
}

func artifactBytes(dir string) (int64, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil || !info.IsDir() || !privatePath(dir, true) {
		return 0, errors.New("invalid journal artifact directory")
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, entry := range files {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return 0, errors.New("invalid journal artifact entry")
		}
		if info.Size() > maxArtifactTotal-total {
			return 0, errors.New("journal artifact quota exceeded")
		}
		total += info.Size()
	}
	return total, nil
}

func (j *Journal) verifyArtifact(out Outcome) error {
	if err := validateArtifactRef(out); err != nil || out.ArtifactID == "" {
		return err
	}
	if _, expired := j.expiredArtifacts[out.ArtifactID]; expired {
		return nil
	}
	return j.verifyArtifactByID(out.ArtifactID, out.ArtifactBytes)
}

func (j *Journal) verifyProjection(c ProjectionCommit) error {
	if _, expired := j.expiredArtifacts[c.ArtifactID]; expired {
		return ErrArtifactExpired
	}
	if err := j.verifyArtifactByID(c.ArtifactID, c.ArtifactBytes); err != nil {
		return err
	}
	for _, id := range c.PinnedArtifacts {
		if err := validateArtifactID(id); err != nil {
			return err
		}
		if _, expired := j.expiredArtifacts[id]; expired {
			return ErrArtifactExpired
		}
		info, err := os.Lstat(filepath.Join(j.path+".artifacts", id))
		if err != nil {
			return err
		}
		if err := j.verifyArtifactByID(id, info.Size()); err != nil {
			return err
		}
	}
	return nil
}

func (j *Journal) verifyArtifactByID(artifactID string, expectedBytes int64) error {
	if err := validateArtifactIDAndSize(artifactID, expectedBytes); err != nil {
		return err
	}
	f, err := j.openArtifact(Outcome{ArtifactID: artifactID, ArtifactBytes: expectedBytes})
	if err != nil {
		return err
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(f, expectedBytes+1))
	if err != nil || n != expectedBytes || hex.EncodeToString(hash.Sum(nil)) != artifactID {
		return errors.New("journal outcome artifact is corrupt")
	}
	return nil
}

func (j *Journal) openArtifact(out Outcome) (*os.File, error) {
	dir := j.path + ".artifacts"
	path := filepath.Join(dir, out.ArtifactID)
	if !privatePath(dir, true) || !privatePath(path, false) {
		return nil, errors.New("journal outcome artifact missing or not private")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Size() != out.ArtifactBytes {
		return nil, errors.New("journal outcome artifact size mismatch")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, errors.Join(errors.New("journal outcome artifact identity changed"), f.Close())
	}
	return f, nil
}

// ReadPrivateArtifact is for trusted recovery code. Never pass its raw output to portable callers.
func (j *Journal) ReadPrivateArtifact(scope RecordScope, recordID string) ([]byte, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	position, ok := j.portablePositions[recordID]
	if j.blocked || j.file == nil || !scope.valid() || !ok || position.scope != scope {
		return nil, errRecordNotFound
	}
	r, err := j.readIndexedRecord(recordID)
	if err != nil {
		return nil, err
	}
	if r.Outcome == nil || r.Outcome.ArtifactID == "" {
		return nil, errRecordNotFound
	}
	if _, expired := j.expiredArtifacts[r.Outcome.ArtifactID]; expired {
		return nil, ErrArtifactExpired
	}
	return j.readVerifiedArtifact(r.Outcome.ArtifactID, r.Outcome.ArtifactBytes)
}

// ReadPrivateArtifactByID reads an integrity-checked artifact authorized for scope.
// Unauthorized callers receive errRecordNotFound without disclosing existence.
func (j *Journal) ReadPrivateArtifactByID(scope RecordScope, artifactID string) ([]byte, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.blocked || j.file == nil || !scope.valid() || validateArtifactID(artifactID) != nil {
		return nil, errRecordNotFound
	}
	size, ok := j.scopeArtifacts[scope][artifactID]
	if !ok {
		return nil, errRecordNotFound
	}
	if _, expired := j.expiredArtifacts[artifactID]; expired {
		return nil, ErrArtifactExpired
	}
	return j.readVerifiedArtifact(artifactID, size)
}

func (j *Journal) readVerifiedArtifact(artifactID string, expectedBytes int64) ([]byte, error) {
	f, err := j.openArtifact(Outcome{ArtifactID: artifactID, ArtifactBytes: expectedBytes})
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, expectedBytes+1))
	if err != nil || int64(len(data)) != expectedBytes ||
		fmt.Sprintf("%x", sha256.Sum256(data)) != artifactID {
		return nil, errors.New("journal outcome artifact is corrupt")
	}
	return data, nil
}

// RetireArtifacts explicitly expires unpinned historical artifact references when
// there are no uncertain operations, then removes their files from disk.
func (j *Journal) RetireArtifacts(scope RecordScope, recordID string, ids []string, reason string) (err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.blocked {
		return errJournalBlocked
	}
	if j.file == nil {
		return os.ErrClosed
	}
	if !scope.valid() || len(ids) == 0 {
		return errors.New("invalid artifact retirement request")
	}
	if j.hasUncertainLocked() {
		return errors.New("cannot retire artifacts while uncertain operations exist")
	}
	activePins := j.activeArtifactPinsLocked()
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if err := validateArtifactID(id); err != nil {
			return err
		}
		if seen[id] {
			continue
		}
		if activePins[id] {
			return fmt.Errorf("artifact %s is still pinned", id)
		}
		if _, ok := j.scopeArtifacts[scope][id]; !ok {
			return errRecordNotFound
		}
		seen[id] = true
		unique = append(unique, id)
	}
	lock, err := j.lockStorage()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	if err := j.appendLocked(Record{
		FormatVersion: 2, RecordID: recordID, SessionID: scope.SessionID,
		TaskID: scope.TaskID, AgentID: scope.AgentID, Kind: KindArtifactExpire,
		ArtifactExpire: &ArtifactExpire{ArtifactIDs: unique, Reason: reason},
	}); err != nil {
		return err
	}
	dir := j.path + ".artifacts"
	removed := false
	for _, id := range unique {
		path := filepath.Join(dir, id)
		if err := os.Remove(path); err == nil {
			removed = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if removed {
		return SyncDirectory(dir)
	}
	return nil
}

func (j *Journal) activeArtifactPinsLocked() map[string]bool {
	pinned := make(map[string]bool)
	for id := range j.artifactPins {
		if _, expired := j.expiredArtifacts[id]; !expired {
			pinned[id] = true
		}
	}
	for _, scopePins := range j.projectionPins {
		for id := range scopePins {
			pinned[id] = true
		}
	}
	return pinned
}

func (j *Journal) pruneOrphanArtifacts() (err error) {
	if len(j.UncertainOperations()) != 0 {
		return nil
	}
	dir := j.path + ".artifacts"
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if !privatePath(dir, true) {
		return errors.New("invalid journal artifact directory")
	}
	lock, err := j.lockStorage()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	activePins := j.activeArtifactPinsLocked()
	removed := false
	for _, entry := range entries {
		name := entry.Name()
		pinned := activePins[name]
		hash, decodeErr := hex.DecodeString(name)
		if pinned || !(strings.HasPrefix(name, ".pending-") || decodeErr == nil && len(hash) == sha256.Size) {
			continue
		}
		path := filepath.Join(dir, name)
		if !privatePath(path, false) {
			return errors.New("invalid private journal artifact")
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		removed = true
	}
	if removed {
		return SyncDirectory(dir)
	}
	return nil
}

func privatePath(path string, directory bool) bool {
	info, err := os.Lstat(path)
	return err == nil && (directory && info.IsDir() || !directory && info.Mode().IsRegular()) &&
		(runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0)
}

// SyncDirectory makes a new directory entry durable where Go supports directory sync.
func SyncDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

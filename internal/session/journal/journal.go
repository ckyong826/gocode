package journal

import (
	"bufio"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
)

var errJournalBlocked = errors.New("journal is blocked")
var errRecordNotFound = errors.New("journal record not found")

type Journal struct {
	mu            sync.Mutex
	file          *os.File
	lock          *os.File
	blocked       bool
	lastSequence  int64
	recordOffsets map[string]int64
	operations    map[string]operationState
	budget        budgetLedger
}

type operationState struct {
	kind   RecordKind
	effect Effect
}

func (j *Journal) indexRecord(r Record, offset int64) {
	j.recordOffsets[r.RecordID] = offset
	j.lastSequence = r.Sequence
	switch r.Kind {
	case KindBudgetLimit:
		j.budget.limit = r.TokenLimit
		return
	case KindBudget:
		j.budget.apply(*r.Budget)
		return
	}
	if r.OperationID == "" {
		return
	}
	state := operationState{kind: r.Kind}
	if r.Outcome != nil {
		state.effect = r.Outcome.Effect
	}
	j.operations[r.OperationID] = state
}

// Create opens a new journal at path in an existing directory.
// It returns an error if the path already exists.
func Create(path string) (*Journal, error) {
	return openJournal(path, os.O_RDWR|os.O_CREATE|os.O_EXCL)
}

// Open validates an existing journal before returning it for appends.
func Open(path string) (*Journal, error) {
	j, err := openJournal(path, os.O_RDWR)
	if err != nil {
		return nil, err
	}
	offset, err := scanRecords(j.file, func(r Record, recordOffset int64) error {
		if r.Sequence <= j.lastSequence {
			return fmt.Errorf("journal sequence %d must be greater than %d", r.Sequence, j.lastSequence)
		}
		if err := j.validateNextRecord(r); err != nil {
			return err
		}
		j.indexRecord(r, recordOffset)
		return nil
	})
	if errors.Is(err, errUnterminatedRecord) {
		info, err := j.file.Stat()
		if err != nil {
			return nil, errors.Join(fmt.Errorf("stat journal before repair: %w", err), j.Close())
		}
		truncated := info.Size() - offset
		if truncated <= 0 {
			return nil, errors.Join(errors.New("journal size changed during recovery"), j.Close())
		}
		if err := j.file.Truncate(offset); err != nil {
			return nil, errors.Join(fmt.Errorf("trim journal tail: %w", err), j.Close())
		}
		if err := j.file.Sync(); err != nil {
			return nil, errors.Join(fmt.Errorf("sync journal repair: %w", err), j.Close())
		}
		if err := j.Append(Record{
			FormatVersion: 2,
			RecordID:      "recovery-" + rand.Text(),
			Kind:          KindRecovery,
			Recovery:      &Recovery{TruncatedBytes: truncated, LastValidOffset: offset},
		}); err != nil {
			return nil, errors.Join(fmt.Errorf("save journal recovery: %w", err), j.Close())
		}
	} else if err != nil {
		return nil, errors.Join(err, j.Close())
	}
	return j, nil
}

func openJournal(path string, flags int) (*Journal, error) {
	// Keep the lock file in place so every opener locks the same file.
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	// Lock the journal in file level
	if err := lockJournalFile(lock); err != nil {
		return nil, errors.Join(fmt.Errorf("lock journal %q: %w", path, err), lock.Close())
	}
	// Open the journal file itself
	file, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return &Journal{
		file:          file,
		lock:          lock,
		recordOffsets: make(map[string]int64),
		operations:    make(map[string]operationState),
		budget:        budgetLedger{charges: make(map[string]budgetCharge)},
	}, nil
}

func (j *Journal) Append(r Record) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.blocked {
		return errJournalBlocked
	}
	if j.file == nil {
		return os.ErrClosed
	}
	if err := j.validateNextRecord(r); err != nil {
		return err
	}
	r.Sequence = j.lastSequence + 1
	offset, err := appendRecord(j.file, r)
	if err != nil {
		if errors.Is(err, errAppendUncertain) {
			j.blocked = true
		}
		return err
	}
	j.indexRecord(r, offset)
	return nil
}

func (j *Journal) validateNextRecord(r Record) error {
	if _, exists := j.recordOffsets[r.RecordID]; exists {
		return fmt.Errorf("duplicate journal record ID %q", r.RecordID)
	}
	if j.budget.limit > 0 && r.Kind != KindBudget && r.Kind != KindRecovery {
		return fmt.Errorf("shared budget journal accepts only budget and recovery records after its limit")
	}
	switch r.Kind {
	case KindBudgetLimit:
		if j.lastSequence != 0 {
			return fmt.Errorf("budget limit must be the first journal record")
		}
		return nil
	case KindAcceptedInput, KindCompletedResponse, KindRecovery, KindTerminal:
		return nil
	case KindBudget:
		if r.Budget != nil {
			return j.budget.check(*r.Budget)
		}
		return nil // ValidateRecord rejects a missing budget payload.
	}
	previous := j.operations[r.OperationID].kind
	var next RecordKind
	switch previous {
	case "":
		next = KindIntent
	case KindIntent:
		next = KindStart
	case KindStart:
		next = KindOutcome
	}
	if next == "" || r.Kind != next {
		return fmt.Errorf("invalid journal operation %q transition from %q to %q", r.OperationID, previous, r.Kind)
	}
	return nil
}

func (j *Journal) lookupRecord(id string) (Record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.blocked {
		return Record{}, errJournalBlocked
	}
	if j.file == nil {
		return Record{}, os.ErrClosed
	}
	offset, ok := j.recordOffsets[id]
	if !ok {
		return Record{}, errRecordNotFound
	}
	reader := io.NewSectionReader(j.file, offset, maxRecordBytes+1)
	line, err := bufio.NewReader(reader).ReadBytes('\n')
	if err != nil {
		return Record{}, fmt.Errorf("read indexed journal record: %w", err)
	}
	record, err := DecodeRecord(line)
	if err != nil {
		return Record{}, err
	}
	if record.RecordID != id {
		return Record{}, errors.New("journal index points to a different record")
	}
	return record, nil
}

// Close releases the journal file and its cross-process lock.
func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.file == nil {
		return nil
	}
	err := j.file.Close()
	j.file = nil
	if j.lock != nil {
		err = errors.Join(err, j.lock.Close())
		j.lock = nil
	}
	return err
}

func (j *Journal) uncertainOperations() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var uncertainOps []string
	for id, op := range j.operations {
		if op.kind == KindStart || (op.kind == KindOutcome && op.effect == EffectUnknown) {
			uncertainOps = append(uncertainOps, id)
		}
	}
	slices.Sort(uncertainOps)
	return uncertainOps
}

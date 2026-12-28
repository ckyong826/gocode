package journal

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
)

var errJournalBlocked = errors.New("journal is blocked")
var errRecordNotFound = errors.New("journal record not found")
var ErrBaseRevisionConflict = errors.New("projection commit base revision conflict")

const maxJournalBytes int64 = 128 << 20
const cleanupReserve int64 = 1 << 20
const outcomeRecordReserve int64 = 16 << 10

type CompactionStats struct {
	Scheduled int
	Completed int
	NoBenefit int
	Failed    int
	Cancelled int
}

type Journal struct {
	orderMu              sync.Mutex
	mu                   sync.Mutex
	file                 *os.File
	path                 string
	segments             []segment
	segmentLimit         int64
	lock                 *os.File
	blocked              bool
	lastSequence         int64
	recordOffsets        map[string]int64
	recordOrder          []indexedRecord
	operations           map[string]operationState
	pendingStarts        int64
	budget               budgetLedger
	portableRecords      map[RecordScope][]PortableRecord
	portablePositions    map[string]scopedPosition
	artifactPins         map[string]struct{}
	projectionPins       map[RecordScope]map[string]struct{}
	expiredArtifacts     map[string]struct{}
	scopeArtifacts       map[RecordScope]map[string]int64
	latestCommit         map[RecordScope]ProjectionCommit
	pendingSchedules     map[RecordScope][]CompactionSchedule
	lastEpisode          map[RecordScope]CompactionEpisode
	compactionStats      map[RecordScope]CompactionStats
	tasks                map[string]TaskState
	taskUpdates          map[string]TaskUpdate
	taskLastSeq          int64
	legacyUnknownEffects bool
	recoveryDamage       bool
	faultWrap            func(appendFile) appendFile
}

type indexedRecord struct {
	id    string
	seq   int64
	scope RecordScope
	kind  RecordKind
}

type operationState struct {
	kind   RecordKind
	effect Effect
}

func (j *Journal) trackScopeArtifact(scope RecordScope, id string, size int64) {
	if !scope.valid() || id == "" {
		return
	}
	if j.scopeArtifacts[scope] == nil {
		j.scopeArtifacts[scope] = make(map[string]int64)
	}
	j.scopeArtifacts[scope][id] = size
}

func (j *Journal) indexRecord(r Record, offset int64) {
	j.recordOffsets[r.RecordID] = offset
	j.lastSequence = r.Sequence
	scope := RecordScope{r.SessionID, r.TaskID, r.AgentID}
	j.recordOrder = append(j.recordOrder, indexedRecord{id: r.RecordID, seq: r.Sequence, scope: scope, kind: r.Kind})
	if scope.valid() && len(r.RecordID) <= maxPortableID && r.Kind != KindLegacy {
		j.portablePositions[r.RecordID] = scopedPosition{scope, len(j.portableRecords[scope])}
		j.portableRecords[scope] = append(j.portableRecords[scope], portable(r))
	}
	if r.Outcome != nil && r.Outcome.ArtifactID != "" {
		j.artifactPins[r.Outcome.ArtifactID] = struct{}{}
		j.trackScopeArtifact(scope, r.Outcome.ArtifactID, r.Outcome.ArtifactBytes)
	}
	switch r.Kind {
	case KindBudgetLimit:
		j.budget.limit = r.TokenLimit
		j.budget.callLimits = maps.Clone(r.CallLimits)
		return
	case KindBudgetAllowance:
		j.budget.applyAllowance(r.TokenLimit, r.CallLimits)
		return
	case KindBudget:
		j.budget.apply(*r.Budget, scope)
		return
	case KindLegacy:
		if r.Legacy != nil && (r.Legacy.UnknownEffects || r.Legacy.TornBytes > 0) {
			j.legacyUnknownEffects = true
		}
		return
	case KindRecovery:
		j.recoveryDamage = true
		return
	case KindTaskUpdated:
		u := *r.TaskUpdate
		u.Task = cloneTaskState(u.Task)
		j.taskUpdates[u.UpdateID] = u
		j.tasks[u.Task.ID] = cloneTaskState(u.Task)
		j.taskLastSeq = r.Sequence
		return
	case KindProjectionCommit:
		c := *r.ProjectionCommit
		j.latestCommit[scope] = c
		j.trackScopeArtifact(scope, c.ArtifactID, c.ArtifactBytes)
		pins := make(map[string]struct{}, len(c.PinnedArtifacts)+1)
		pins[c.ArtifactID] = struct{}{}
		for _, id := range c.PinnedArtifacts {
			pins[id] = struct{}{}
			if _, ok := j.scopeArtifacts[scope][id]; !ok {
				var size int64
				if info, err := os.Lstat(filepath.Join(j.path+".artifacts", id)); err == nil {
					size = info.Size()
				}
				j.trackScopeArtifact(scope, id, size)
			}
		}
		j.projectionPins[scope] = pins
		j.removeSatisfiedSchedules(scope, c.SatisfiedScheduleIDs)
		return
	case KindCompactionSchedule:
		s := *r.CompactionSchedule
		stats := j.compactionStats[scope]
		stats.Scheduled++
		j.compactionStats[scope] = stats
		j.pendingSchedules[scope] = append(j.pendingSchedules[scope], s)
		return
	case KindCompactionEpisode:
		ep := *r.CompactionEpisode
		j.lastEpisode[scope] = ep
		stats := j.compactionStats[scope]
		switch ep.Status {
		case CompactionCompleted:
			stats.Completed++
		case CompactionNoBenefit:
			stats.NoBenefit++
		case CompactionFailed:
			stats.Failed++
		case CompactionCancelled:
			stats.Cancelled++
		}
		j.compactionStats[scope] = stats
		j.removeSatisfiedSchedules(scope, ep.ScheduleIDs)
		return
	case KindArtifactExpire:
		for _, id := range r.ArtifactExpire.ArtifactIDs {
			j.expiredArtifacts[id] = struct{}{}
			delete(j.artifactPins, id)
			if _, ok := j.scopeArtifacts[scope][id]; !ok {
				j.trackScopeArtifact(scope, id, 0)
			}
		}
		return
	}
	if r.OperationID == "" {
		return
	}
	switch r.Kind {
	case KindStart:
		j.pendingStarts++
	case KindOutcome:
		j.pendingStarts--
	}
	state := operationState{kind: r.Kind}
	if r.Outcome != nil {
		state.effect = r.Outcome.Effect
	}
	j.operations[r.OperationID] = state
}

func (j *Journal) removeSatisfiedSchedules(scope RecordScope, ids []string) {
	if len(ids) == 0 {
		return
	}
	done := make(map[string]bool, len(ids))
	for _, id := range ids {
		done[id] = true
	}
	remaining := j.pendingSchedules[scope][:0]
	for _, sched := range j.pendingSchedules[scope] {
		if !done[sched.ScheduleID] {
			remaining = append(remaining, sched)
		}
	}
	if len(remaining) == 0 {
		delete(j.pendingSchedules, scope)
	} else {
		j.pendingSchedules[scope] = remaining
	}
}

// Create opens a new journal at path in an existing directory.
// It returns an error if the path already exists.
func Create(path string) (*Journal, error) {
	return openJournal(path, os.O_RDWR|os.O_CREATE|os.O_EXCL)
}

// Open validates an existing journal before returning it for appends.
func Open(path string) (*Journal, error) {
	return open(path, true)
}

// Verify checks the journal without repairing its data or removing artifacts.
func Verify(path string) error {
	j, err := open(path, false)
	if err != nil {
		return err
	}
	return j.Close()
}

func open(path string, repair bool) (*Journal, error) {
	j, err := openJournal(path, os.O_RDWR)
	if err != nil {
		return nil, err
	}
	paths, err := SegmentPaths(path)
	if err != nil {
		return nil, errors.Join(err, j.Close())
	}
	var base, offset, size int64
	var torn bool
	for i, path := range paths {
		if i != 0 {
			if _, err := os.Lstat(path + ".ref"); errors.Is(err, os.ErrNotExist) {
				if !repair {
					return nil, errors.Join(err, j.Close())
				}
				if err := saveSegmentReference(path); err != nil {
					return nil, errors.Join(err, j.Close())
				}
			}
			if !privatePath(path, false) {
				return nil, errors.Join(errors.New("invalid private journal segment"), j.Close())
			}
			f, err := os.OpenFile(path, os.O_RDWR, 0600)
			if err != nil {
				return nil, errors.Join(err, j.Close())
			}
			j.file = f
			j.segments = append(j.segments, segment{file: f, start: base})
		}
		info, err := j.file.Stat()
		// A standalone journal written before segmentation can exceed a segment.
		if err != nil || info.Size() > maxJournalBytes-base ||
			len(paths) > 1 && info.Size() > maxSegmentBytes && i > 0 {
			return nil, errors.Join(errors.New("journal unreadable or exceeds log quota"), err, j.Close())
		}
		size = info.Size()
		if size == 0 && i != len(paths)-1 {
			return nil, errors.Join(errors.New("empty journal segment before final segment"), j.Close())
		}
		offset, err = j.scanSegment(base)
		torn = errors.Is(err, errUnterminatedRecord)
		if err != nil && (!torn || !repair || i != len(paths)-1) {
			return nil, errors.Join(err, j.Close())
		}
		base += size
	}
	// A superseded snapshot may already have been retired. Only the final
	// revision per scope and its dependencies must still exist on disk.
	for _, commit := range j.latestCommit {
		if err := j.verifyProjection(commit); err != nil {
			return nil, errors.Join(err, j.Close())
		}
	}
	if !repair {
		return j, nil
	}
	if err := j.reconcileReservations(); err != nil {
		return nil, errors.Join(err, j.Close())
	}
	if err := j.resumeTailRepair(offset, size, torn); err != nil {
		return nil, errors.Join(err, j.Close())
	}
	if err := j.pruneOrphanArtifacts(); err != nil {
		return nil, errors.Join(err, j.Close())
	}
	return j, nil
}

func (j *Journal) scanSegment(base int64) (int64, error) {
	return scanRecords(j.file, func(r Record, recordOffset int64) error {
		if r.Sequence <= j.lastSequence {
			return fmt.Errorf("journal sequence %d must be greater than %d", r.Sequence, j.lastSequence)
		}
		if err := j.validateNextRecord(r); err != nil {
			return err
		}
		j.indexRecord(r, base+recordOffset)
		return nil
	})
}

func openJournal(path string, flags int) (*Journal, error) {
	path = filepath.Clean(path)
	// Keep the lock file in place so every opener locks the same file.
	lock, err := LockPath(path + ".lock")
	if err != nil {
		return nil, fmt.Errorf("lock journal %q: %w", path, err)
	}
	if flags&os.O_CREATE == 0 && !privatePath(path, false) {
		_, err := os.Lstat(path)
		if err == nil {
			err = errors.New("journal file is not private and regular")
		}
		return nil, errors.Join(err, lock.Close())
	}
	if flags&os.O_CREATE != 0 {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			parts, err := SegmentPaths(path)
			if err != nil || len(parts) != 1 {
				return nil, errors.Join(errors.New("existing journal segments prevent creating a new base"), err, lock.Close())
			}
			for _, suffix := range []string{".repair", ".artifacts"} {
				if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
					return nil, errors.Join(errors.New("existing journal evidence prevents creating a new base"), err, lock.Close())
				}
			}
		}
	}
	// Open the journal file itself
	file, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	if flags&os.O_CREATE != 0 {
		if err := SyncDirectory(filepath.Dir(path)); err != nil {
			return nil, errors.Join(err, file.Close(), lock.Close())
		}
	}
	return &Journal{
		file:              file,
		path:              path,
		segments:          []segment{{file: file}},
		segmentLimit:      maxSegmentBytes,
		lock:              lock,
		recordOffsets:     make(map[string]int64),
		operations:        make(map[string]operationState),
		budget:            budgetLedger{charges: make(map[string]budgetCharge), counts: make(map[BudgetCategory]int)},
		portableRecords:   make(map[RecordScope][]PortableRecord),
		portablePositions: make(map[string]scopedPosition),
		artifactPins:      make(map[string]struct{}),
		projectionPins:    make(map[RecordScope]map[string]struct{}),
		expiredArtifacts:  make(map[string]struct{}),
		scopeArtifacts:    make(map[RecordScope]map[string]int64),
		latestCommit:      make(map[RecordScope]ProjectionCommit),
		pendingSchedules:  make(map[RecordScope][]CompactionSchedule),
		lastEpisode:       make(map[RecordScope]CompactionEpisode),
		compactionStats:   make(map[RecordScope]CompactionStats),
		tasks:             make(map[string]TaskState),
		taskUpdates:       make(map[string]TaskUpdate),
	}, nil
}

func (j *Journal) Append(r Record) (err error) {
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
	return j.appendLocked(r)
}

func (j *Journal) appendLocked(r Record) error {
	if j.blocked {
		return errJournalBlocked
	}
	if j.file == nil {
		return os.ErrClosed
	}
	if err := j.validateNextRecord(r); err != nil {
		return err
	}
	if r.Kind == KindProjectionCommit && r.ProjectionCommit != nil {
		if err := j.verifyProjection(*r.ProjectionCommit); err != nil {
			return err
		}
	}
	limit := maxJournalBytes - cleanupReserve - j.pendingStarts*outcomeRecordReserve
	switch r.Kind {
	case KindStart:
		if err := j.reserveOutcomeArtifact(); err != nil {
			return err
		}
		limit -= outcomeRecordReserve
	case KindOutcome:
		limit += outcomeRecordReserve
	case KindRecovery, KindTerminal:
		limit += cleanupReserve
	}
	info, err := j.file.Stat()
	if err != nil {
		return err
	}
	var reservation string
	if r.Kind == KindOutcome {
		reservation = j.reservationPath(r.OperationID)
	}
	remaining, err := j.storageRemaining(r.Kind == KindRecovery || r.Kind == KindTerminal, reservation)
	if err != nil {
		return err
	}
	if r.Kind == KindStart {
		remaining -= durableOutcomeReserve
		if remaining <= 0 {
			return errors.New("journal storage cannot reserve an outcome and terminal record")
		}
		reservation = j.reservationPath(r.OperationID)
		if err := saveReservation(reservation); err != nil {
			return err
		}
	}
	base := j.segments[len(j.segments)-1].start
	limit = min(limit-base, info.Size()+remaining)
	r.Sequence = j.lastSequence + 1
	targetFile := appendFile(j.file)
	if j.faultWrap != nil {
		targetFile = j.faultWrap(targetFile)
	}
	offset, err := appendRecordBounded(targetFile, r, min(limit, j.segmentLimit))
	if errors.Is(err, errLogQuota) && limit > j.segmentLimit && info.Size() != 0 {
		if rotateErr := j.rotateSegment(base + info.Size()); rotateErr != nil {
			err = rotateErr
		} else {
			base += info.Size()
			targetFile = appendFile(j.file)
			if j.faultWrap != nil {
				targetFile = j.faultWrap(targetFile)
			}
			offset, err = appendRecordBounded(targetFile, r, min(limit-info.Size(), j.segmentLimit))
		}
	}
	if err != nil {
		if errors.Is(err, errAppendUncertain) {
			j.blocked = true
		} else if r.Kind == KindStart {
			err = errors.Join(err, releaseReservation(reservation))
		}
		return err
	}
	j.indexRecord(r, base+offset)
	if r.Kind == KindOutcome {
		// A saved outcome stays authoritative even when releasing its reserve fails.
		// Reopening reconciles any leftover marker.
		_ = releaseReservation(reservation)
	}
	return nil
}

func (j *Journal) validateNextRecord(r Record) error {
	if _, exists := j.recordOffsets[r.RecordID]; exists {
		return fmt.Errorf("duplicate journal record ID %q", r.RecordID)
	}
	if j.budget.limit > 0 && r.Kind != KindBudget && r.Kind != KindRecovery && r.Kind != KindBudgetAllowance {
		return fmt.Errorf("shared budget journal accepts only budget, allowance, and recovery records after its limit")
	}
	switch r.Kind {
	case KindToolResult:
		if r.Outcome != nil {
			return j.verifyArtifact(*r.Outcome)
		}
		return nil
	case KindBudgetLimit:
		if j.lastSequence != 0 {
			return fmt.Errorf("budget limit must be the first journal record")
		}
		return nil
	case KindBudgetAllowance:
		if j.budget.limit == 0 {
			return fmt.Errorf("budget allowance requires an existing budget limit")
		}
		return nil
	case KindTaskUpdated:
		if r.TaskUpdate != nil {
			return j.validateTaskTransitionLocked(RecordScope{r.SessionID, r.TaskID, r.AgentID}, *r.TaskUpdate)
		}
		return nil
	case KindAcceptedInput, KindCompletedResponse, KindRecovery, KindTerminal, KindLegacy, KindCompactionSchedule, KindCompactionEpisode, KindArtifactExpire:
		return nil
	case KindProjectionCommit:
		if r.ProjectionCommit == nil {
			return nil
		}
		scope := RecordScope{r.SessionID, r.TaskID, r.AgentID}
		current := j.latestCommit[scope]
		if r.ProjectionCommit.BaseRevision != current.Revision {
			return fmt.Errorf("%w: got base %d, current %d", ErrBaseRevisionConflict, r.ProjectionCommit.BaseRevision, current.Revision)
		}
		if r.ProjectionCommit.SourceCursor < current.SourceCursor {
			return fmt.Errorf("projection commit source cursor %d regressed below %d", r.ProjectionCommit.SourceCursor, current.SourceCursor)
		}
		return nil
	case KindBudget:
		if r.Budget != nil {
			return j.budget.check(*r.Budget, RecordScope{r.SessionID, r.TaskID, r.AgentID})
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
	if r.Kind == KindOutcome && r.Outcome != nil {
		return j.verifyArtifact(*r.Outcome)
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
	return j.readIndexedRecord(id)
}

func (j *Journal) readIndexedRecord(id string) (Record, error) {
	offset, ok := j.recordOffsets[id]
	if !ok {
		return Record{}, errRecordNotFound
	}
	index := sort.Search(len(j.segments), func(i int) bool { return j.segments[i].start > offset }) - 1
	if index < 0 {
		return Record{}, errors.New("journal record offset is outside its segments")
	}
	location := j.segments[index]
	reader := io.NewSectionReader(location.file, offset-location.start, maxRecordBytes+1)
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
	var err error
	for _, part := range j.segments {
		err = errors.Join(err, part.file.Close())
	}
	j.file = nil
	if j.lock != nil {
		err = errors.Join(err, j.lock.Close())
		j.lock = nil
	}
	return err
}

// WithOrderLock serializes short acceptance and execution-start ordering checks
// without holding the lock across user approval waits or tool execution.
func (j *Journal) WithOrderLock(fn func() error) error {
	j.orderMu.Lock()
	defer j.orderMu.Unlock()
	return fn()
}

// LastSequence returns the highest committed sequence number in the journal.
func (j *Journal) LastSequence() int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.lastSequence
}

// ProjectionCursor stops before any accepted input absent from the source.
// This also covers inputs that arrived during a previous reduction.
func (j *Journal) ProjectionCursor(scope RecordScope, after int64, included map[string]bool) int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	start := sort.Search(len(j.recordOrder), func(i int) bool { return j.recordOrder[i].seq > after })
	for _, entry := range j.recordOrder[start:] {
		if entry.kind == KindAcceptedInput && entry.scope == scope && !included[entry.id] {
			return entry.seq - 1
		}
	}
	return j.lastSequence
}

// IsBlocked reports whether an uncertain sync froze this journal handle until reopen.
func (j *Journal) IsBlocked() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.blocked
}

// LatestProjectionCommit returns the latest durable projection commit for scope.
func (j *Journal) LatestProjectionCommit(scope RecordScope) (ProjectionCommit, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !scope.valid() {
		return ProjectionCommit{}, false
	}
	c, ok := j.latestCommit[scope]
	return c, ok
}

// PendingSchedules returns compaction schedules for scope not yet satisfied or closed.
func (j *Journal) PendingSchedules(scope RecordScope) []CompactionSchedule {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !scope.valid() {
		return nil
	}
	return slices.Clone(j.pendingSchedules[scope])
}

// LastEpisode returns the most recent compaction episode record for scope.
func (j *Journal) LastEpisode(scope RecordScope) (CompactionEpisode, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !scope.valid() {
		return CompactionEpisode{}, false
	}
	ep, ok := j.lastEpisode[scope]
	return ep, ok
}

// CompactionStats returns cumulative durable compaction counters for scope.
func (j *Journal) CompactionStats(scope RecordScope) CompactionStats {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !scope.valid() {
		return CompactionStats{}
	}
	return j.compactionStats[scope]
}

// RecordsAfter returns all durable records in scope with Sequence > afterSeq,
// ordered by sequence, for trusted in-process replay from a projection source cursor.
func (j *Journal) RecordsAfter(scope RecordScope, afterSeq int64) ([]Record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.blocked {
		return nil, errJournalBlocked
	}
	if j.file == nil {
		return nil, os.ErrClosed
	}
	if !scope.valid() {
		return nil, errRecordNotFound
	}
	var out []Record
	for _, entry := range j.recordOrder {
		if entry.seq <= afterSeq || entry.scope != scope {
			continue
		}
		rec, err := j.readIndexedRecord(entry.id)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

func (j *Journal) hasUncertainLocked() bool {
	for _, op := range j.operations {
		if op.kind == KindStart || (op.kind == KindOutcome && op.effect == EffectUnknown) {
			return true
		}
	}
	return false
}

// UncertainOperations returns saved operations whose external effects need review.
func (j *Journal) UncertainOperations() []string {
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

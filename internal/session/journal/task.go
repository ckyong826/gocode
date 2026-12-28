package journal

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

var (
	ErrTaskRevisionConflict = errors.New("task revision conflict")
	ErrTaskUpdateConflict   = errors.New("task update ID already used with different payload")
	ErrCannotDowngradeTask  = errors.New("persistent task cannot be downgraded to simple mode")
	ErrTaskOwnerMismatch    = errors.New("task update must come from owning parent session and agent")
	ErrTaskNotFound         = errors.New("task not found")
)

type TaskMode string

const (
	TaskModeSimple     TaskMode = "simple"
	TaskModePersistent TaskMode = "persistent"
)

type TaskStatus string

const (
	TaskStatusOpen      TaskStatus = "open"
	TaskStatusPaused    TaskStatus = "paused"
	TaskStatusCompleted TaskStatus = "completed"
	TaskStatusArchived  TaskStatus = "archived"
	TaskStatusClosed    TaskStatus = "closed"
)

type TaskWorkItem struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"` // pending, in_progress, done, blocked
}

type TaskConflict struct {
	ID         string `json:"id"`
	Summary    string `json:"summary"`
	Resolved   bool   `json:"resolved"`
	Resolution string `json:"resolution,omitempty"`
}

type TaskVerification struct {
	Status        string   `json:"status"` // pending, passed, failed, stale
	TaskRevision  uint64   `json:"task_revision,omitempty"`
	InputRevision uint64   `json:"input_revision,omitempty"`
	EvidenceRefs  []string `json:"evidence_refs,omitempty"`
	Summary       string   `json:"summary,omitempty"`
	ModelReviewed bool     `json:"model_reviewed,omitempty"`
}

// TaskState is the durable structured representation of a tracked task.
type TaskState struct {
	ID                 string           `json:"id"`
	OwnerSessionID     string           `json:"owner_session_id"`
	OwnerAgentID       string           `json:"owner_agent_id"`
	HandoverFrom       string           `json:"handover_from,omitempty"`
	Mode               TaskMode         `json:"mode"`
	Status             TaskStatus       `json:"status"`
	Revision           uint64           `json:"revision"`
	Generation         uint64           `json:"generation"`
	InputRevision      uint64           `json:"input_revision"`
	Objective          string           `json:"objective"`
	OriginalMsgRefs    []string         `json:"original_message_refs,omitempty"`
	UnresolvedInputIDs []string         `json:"unresolved_input_ids,omitempty"`
	Requirements       []string         `json:"requirements,omitempty"`
	Conflicts          []TaskConflict   `json:"conflicts,omitempty"`
	AcceptanceCriteria []string         `json:"acceptance_criteria,omitempty"`
	WorkItems          []TaskWorkItem   `json:"work_items,omitempty"`
	Decisions          []string         `json:"decisions,omitempty"`
	FileRefs           []string         `json:"file_refs,omitempty"`
	EvidenceRefs       []string         `json:"evidence_refs,omitempty"`
	Verification       TaskVerification `json:"verification"`
	CloseReason        string           `json:"close_reason,omitempty"`
}

// TaskUpdate is appended to the owning parent's authoritative task_updated stream.
type TaskUpdate struct {
	UpdateID         string    `json:"update_id"`
	ExpectedRevision uint64    `json:"expected_revision"`
	Task             TaskState `json:"task"`
}

// TaskSnapshot is an optional replaceable cache rebuilt from the authoritative
// task_updated stream whenever missing, stale, corrupt, or ahead of the journal.
type TaskSnapshot struct {
	FormatVersion int                  `json:"format_version"`
	LastSequence  int64                `json:"last_sequence"`
	Digest        string               `json:"digest"`
	Tasks         map[string]TaskState `json:"tasks"`
}

func cloneTaskState(t TaskState) TaskState {
	t.OriginalMsgRefs = slices.Clone(t.OriginalMsgRefs)
	t.UnresolvedInputIDs = slices.Clone(t.UnresolvedInputIDs)
	t.Requirements = slices.Clone(t.Requirements)
	t.Conflicts = slices.Clone(t.Conflicts)
	t.AcceptanceCriteria = slices.Clone(t.AcceptanceCriteria)
	t.WorkItems = slices.Clone(t.WorkItems)
	t.Decisions = slices.Clone(t.Decisions)
	t.FileRefs = slices.Clone(t.FileRefs)
	t.EvidenceRefs = slices.Clone(t.EvidenceRefs)
	t.Verification.EvidenceRefs = slices.Clone(t.Verification.EvidenceRefs)
	return t
}

func validateTaskUpdate(u TaskUpdate) error {
	if strings.TrimSpace(u.UpdateID) == "" || len(u.UpdateID) > maxPortableID {
		return errors.New("task update requires a valid update_id")
	}
	t := u.Task
	if strings.TrimSpace(t.ID) == "" || len(t.ID) > maxPortableID {
		return errors.New("task requires a valid ID")
	}
	if strings.TrimSpace(t.OwnerSessionID) == "" || strings.TrimSpace(t.OwnerAgentID) == "" {
		return errors.New("task requires owner session and agent IDs")
	}
	if t.Mode != TaskModePersistent {
		return errors.New("durable task_updated records must use persistent mode")
	}
	switch t.Status {
	case TaskStatusOpen, TaskStatusPaused, TaskStatusCompleted, TaskStatusArchived, TaskStatusClosed:
	default:
		return fmt.Errorf("invalid task status: %q", t.Status)
	}
	if t.Revision != u.ExpectedRevision+1 {
		return fmt.Errorf("task revision %d must equal expected_revision %d + 1", t.Revision, u.ExpectedRevision)
	}
	if strings.TrimSpace(t.Objective) == "" || !utf8.ValidString(t.Objective) {
		return errors.New("task requires valid UTF-8 objective")
	}
	for _, wi := range t.WorkItems {
		if strings.TrimSpace(wi.ID) == "" || strings.TrimSpace(wi.Title) == "" {
			return errors.New("invalid task work item")
		}
		switch wi.Status {
		case "pending", "in_progress", "done", "blocked":
		default:
			return fmt.Errorf("invalid task work item status: %q", wi.Status)
		}
	}
	if t.Verification.Status != "" {
		switch t.Verification.Status {
		case "pending", "passed", "failed", "stale":
		default:
			return fmt.Errorf("invalid task verification status: %q", t.Verification.Status)
		}
	}
	return nil
}

func taskOwnerKey(sessionID, agentID string) string {
	return sessionID + ":" + agentID
}

// AppendTaskUpdate applies an idempotent, revision-checked update to the
// authoritative task_updated stream in the owning parent's journal.
func (j *Journal) AppendTaskUpdate(scope RecordScope, recordID string, update TaskUpdate) error {
	if err := validateTaskUpdate(update); err != nil {
		return err
	}
	if !scope.Valid() {
		return errors.New("valid scope required for task update")
	}
	if scope.SessionID != update.Task.OwnerSessionID || scope.AgentID != update.Task.OwnerAgentID {
		return ErrTaskOwnerMismatch
	}
	j.mu.Lock()
	if prev, ok := j.taskUpdates[update.UpdateID]; ok {
		j.mu.Unlock()
		if reflect.DeepEqual(prev, update) {
			return nil // Idempotent retry of exact update ID.
		}
		return ErrTaskUpdateConflict
	}
	j.mu.Unlock()

	rec := Record{
		FormatVersion: 2,
		RecordID:      recordID,
		SessionID:     scope.SessionID,
		TaskID:        scope.TaskID,
		AgentID:       scope.AgentID,
		Kind:          KindTaskUpdated,
		TaskUpdate:    &update,
	}
	return j.Append(rec)
}

func (j *Journal) validateTaskTransitionLocked(scope RecordScope, u TaskUpdate) error {
	if prev, ok := j.taskUpdates[u.UpdateID]; ok {
		if !reflect.DeepEqual(prev, u) {
			return ErrTaskUpdateConflict
		}
		return fmt.Errorf("duplicate task update ID %q", u.UpdateID)
	}
	if scope.SessionID != u.Task.OwnerSessionID || scope.AgentID != u.Task.OwnerAgentID {
		return ErrTaskOwnerMismatch
	}
	existing, exists := j.tasks[u.Task.ID]
	if !exists {
		if u.ExpectedRevision != 0 {
			return fmt.Errorf("%w: task %q does not exist (expected %d)", ErrTaskRevisionConflict, u.Task.ID, u.ExpectedRevision)
		}
		return nil
	}
	if existing.Mode == TaskModePersistent && u.Task.Mode != TaskModePersistent {
		return ErrCannotDowngradeTask
	}
	if u.ExpectedRevision != existing.Revision {
		return fmt.Errorf("%w: expected %d, current %d", ErrTaskRevisionConflict, u.ExpectedRevision, existing.Revision)
	}
	prevOwner := taskOwnerKey(existing.OwnerSessionID, existing.OwnerAgentID)
	nextOwner := taskOwnerKey(u.Task.OwnerSessionID, u.Task.OwnerAgentID)
	if prevOwner != nextOwner && u.Task.HandoverFrom != prevOwner {
		return fmt.Errorf("%w: owned by %s, got %s without handover link", ErrTaskOwnerMismatch, prevOwner, nextOwner)
	}
	return nil
}

// Task returns the latest authoritative TaskState by ID.
func (j *Journal) Task(id string) (TaskState, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	t, ok := j.tasks[id]
	if !ok {
		return TaskState{}, false
	}
	return cloneTaskState(t), true
}

// Tasks returns all persistent tasks in deterministic ID order.
func (j *Journal) Tasks() []TaskState {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.tasks) == 0 {
		return nil
	}
	ids := make([]string, 0, len(j.tasks))
	for id := range j.tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]TaskState, 0, len(ids))
	for _, id := range ids {
		out = append(out, cloneTaskState(j.tasks[id]))
	}
	return out
}

func computeTasksDigest(tasks map[string]TaskState) string {
	ids := make([]string, 0, len(tasks))
	for id := range tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, id := range ids {
		_ = enc.Encode(tasks[id])
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (j *Journal) taskSnapshotPath() string {
	return j.path + ".tasks.snapshot.json"
}

// WriteTaskSnapshot writes the optional replaceable task snapshot file atomically.
func (j *Journal) WriteTaskSnapshot() error {
	j.mu.Lock()
	if j.blocked {
		j.mu.Unlock()
		return errJournalBlocked
	}
	if j.file == nil {
		j.mu.Unlock()
		return os.ErrClosed
	}
	snap := TaskSnapshot{
		FormatVersion: 2,
		LastSequence:  j.taskLastSeq,
		Digest:        computeTasksDigest(j.tasks),
		Tasks:         maps.Clone(j.tasks),
	}
	path := j.taskSnapshotPath()
	j.mu.Unlock()

	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".task-snap-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return SyncDirectory(filepath.Dir(path))
}

// LoadTaskSnapshot loads the optional snapshot if and only if it matches the
// authoritative task_updated stream. If missing, stale, corrupt, or ahead of
// the stream, it rebuilds directly from the journal and returns rebuilt=true.
func (j *Journal) LoadTaskSnapshot() (snap TaskSnapshot, rebuilt bool, err error) {
	j.mu.Lock()
	if j.blocked {
		j.mu.Unlock()
		return TaskSnapshot{}, false, errJournalBlocked
	}
	if j.file == nil {
		j.mu.Unlock()
		return TaskSnapshot{}, false, os.ErrClosed
	}
	wantSeq := j.taskLastSeq
	wantDigest := computeTasksDigest(j.tasks)
	authTasks := make(map[string]TaskState, len(j.tasks))
	for k, v := range j.tasks {
		authTasks[k] = cloneTaskState(v)
	}
	path := j.taskSnapshotPath()
	j.mu.Unlock()

	rebuild := func() (TaskSnapshot, bool, error) {
		fresh := TaskSnapshot{
			FormatVersion: 2,
			LastSequence:  wantSeq,
			Digest:        wantDigest,
			Tasks:         authTasks,
		}
		_ = j.WriteTaskSnapshot()
		return fresh, true, nil
	}

	if !privatePath(path, false) {
		return rebuild()
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || len(data) == 0 || len(data) > maxRecordBytes {
		return rebuild()
	}
	var loaded TaskSnapshot
	if err := json.Unmarshal(data, &loaded); err != nil {
		return rebuild()
	}
	// Stale, ahead, or digest-mismatched snapshot MUST be rebuilt from authoritative stream.
	if loaded.FormatVersion != 2 || loaded.LastSequence != wantSeq || loaded.Digest != wantDigest ||
		computeTasksDigest(loaded.Tasks) != wantDigest {
		return rebuild()
	}
	return loaded, false, nil
}

// ReadAcceptedInput returns the verbatim text of an accepted_input record
// authorized for sessionID + agentID (used by task reopen to restore originals).
func (j *Journal) ReadAcceptedInput(sessionID, agentID, recordID string) (string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.blocked {
		return "", errJournalBlocked
	}
	if j.file == nil {
		return "", os.ErrClosed
	}
	if sessionID == "" || agentID == "" || recordID == "" {
		return "", errRecordNotFound
	}
	rec, err := j.readIndexedRecord(recordID)
	if err != nil {
		return "", errRecordNotFound
	}
	if rec.Kind != KindAcceptedInput || rec.Input == nil || rec.SessionID != sessionID || rec.AgentID != agentID {
		return "", errRecordNotFound
	}
	return rec.Input.Text, nil
}

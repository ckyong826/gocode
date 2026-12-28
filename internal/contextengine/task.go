package contextengine

import (
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/ckyong826/gocode/internal/session/journal"
)

var (
	ErrReopenReconciliationRequired = errors.New("task reopen stopped for reconciliation: original accepted input unavailable")
	ErrStaleCompletionReplan        = errors.New("stale task completion rejected: newer accepted input or revision requires replanning")
	ErrUndrainedInputs              = errors.New("completion blocked: undrained accepted inputs must be accounted for")
)

// IncompleteCompletionError reports deterministic gate failures instead of
// claiming unverified completion.
type IncompleteCompletionError struct {
	TaskID  string
	Reasons []string
}

func (e *IncompleteCompletionError) Error() string {
	return fmt.Sprintf("task %q completion incomplete: %s", e.TaskID, strings.Join(e.Reasons, "; "))
}

// CompletionCheck captures the model review and deterministic gate inputs.
type CompletionCheck struct {
	TaskID                string
	ExpectedRevision      uint64
	ExpectedGeneration    uint64
	ExpectedInputRevision uint64
	ObservedInputSeq      int64
	ModelReviewed         bool
	EvidenceRefs          []string
	Summary               string
	Cancelled             bool
	UndrainedInputs       []string
}

// ReopenedTask holds a reopened persistent task plus its restored verbatim original texts.
type ReopenedTask struct {
	Task             journal.TaskState
	OriginalMessages map[string]string // recordID -> verbatim original text
}

// TaskService manages lightweight in-memory simple todos and persistent tasks
// backed by the owning parent's authoritative task_updated journal stream.
type TaskService struct {
	mu      sync.Mutex
	journal *journal.Journal
	scope   journal.RecordScope
	simple  map[string]journal.TaskState
}

func NewTaskService(j *journal.Journal, scope journal.RecordScope) *TaskService {
	return &TaskService{
		journal: j,
		scope:   scope,
		simple:  make(map[string]journal.TaskState),
	}
}

// ShouldPromote reports whether explicit promotion criteria are met:
// tracked items spanning multiple steps, cross-run verification, or user request.
func ShouldPromote(t journal.TaskState, crossRunVerification, userRequested bool) bool {
	if t.Mode == journal.TaskModePersistent {
		return true
	}
	return len(t.WorkItems) >= 2 || len(t.AcceptanceCriteria) >= 2 || crossRunVerification || userRequested
}

// CreateSimple opens a lightweight in-memory todo for simple tasks.
func (s *TaskService) CreateSimple(id, objective string, originalMsgRefs []string) (journal.TaskState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(id) == "" || strings.TrimSpace(objective) == "" {
		return journal.TaskState{}, errors.New("task ID and objective are required")
	}
	if _, exists := s.simple[id]; exists {
		return journal.TaskState{}, fmt.Errorf("simple task %q already exists", id)
	}
	if s.journal != nil {
		if _, exists := s.journal.Task(id); exists {
			return journal.TaskState{}, fmt.Errorf("persistent task %q already exists", id)
		}
	}
	refs := uniqueStrings(originalMsgRefs)
	task := journal.TaskState{
		ID:                 id,
		OwnerSessionID:     s.scope.SessionID,
		OwnerAgentID:       s.scope.AgentID,
		Mode:               journal.TaskModeSimple,
		Status:             journal.TaskStatusOpen,
		Revision:           1,
		Generation:         1,
		InputRevision:      uint64(max(1, len(refs))),
		Objective:          objective,
		OriginalMsgRefs:    refs,
		UnresolvedInputIDs: slices.Clone(refs),
		Verification:       journal.TaskVerification{Status: "pending"},
	}
	s.simple[id] = task
	return task, nil
}

// Promote upgrades a simple todo to a durable persistent task in the owning
// parent's authoritative task_updated stream. Model or user may promote early;
// once promoted, downgrade is forbidden.
func (s *TaskService) Promote(id, updateID string) (journal.TaskState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.journal == nil || !s.scope.Valid() {
		return journal.TaskState{}, errors.New("persistent task promotion requires an authorized parent journal")
	}
	if existing, ok := s.journal.Task(id); ok {
		return existing, nil
	}
	simple, ok := s.simple[id]
	if !ok {
		return journal.TaskState{}, journal.ErrTaskNotFound
	}
	simple.Mode = journal.TaskModePersistent
	simple.OwnerSessionID = s.scope.SessionID
	simple.OwnerAgentID = s.scope.AgentID
	simple.Revision = 1
	if updateID == "" {
		updateID = "promote-" + id + "-" + rand.Text()
	}
	if err := s.appendDurableLocked(updateID, 0, simple); err != nil {
		return journal.TaskState{}, err
	}
	delete(s.simple, id)
	return simple, nil
}

// Downgrade is explicitly forbidden for persistent tasks to prevent bypassing gates.
func (s *TaskService) Downgrade(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.journal != nil {
		if t, ok := s.journal.Task(id); ok && t.Mode == journal.TaskModePersistent {
			return journal.ErrCannotDowngradeTask
		}
	}
	return nil
}

// Create creates a persistent task directly in the owning parent's journal.
func (s *TaskService) Create(updateID string, task journal.TaskState) (journal.TaskState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.journal == nil || !s.scope.Valid() {
		return journal.TaskState{}, errors.New("persistent task creation requires an authorized parent journal")
	}
	if strings.TrimSpace(task.ID) == "" {
		task.ID = "task-" + rand.Text()
	}
	task.OwnerSessionID = s.scope.SessionID
	task.OwnerAgentID = s.scope.AgentID
	task.Mode = journal.TaskModePersistent
	if task.Status == "" {
		task.Status = journal.TaskStatusOpen
	}
	task.Revision = 1
	if task.Generation == 0 {
		task.Generation = 1
	}
	task.OriginalMsgRefs = uniqueStrings(task.OriginalMsgRefs)
	if len(task.UnresolvedInputIDs) == 0 && len(task.OriginalMsgRefs) > 0 {
		task.UnresolvedInputIDs = slices.Clone(task.OriginalMsgRefs)
	}
	if task.InputRevision == 0 {
		task.InputRevision = uint64(max(1, len(task.OriginalMsgRefs)))
	}
	if task.Verification.Status == "" {
		task.Verification.Status = "pending"
	}
	if updateID == "" {
		updateID = "create-" + task.ID + "-" + rand.Text()
	}
	if err := s.appendDurableLocked(updateID, 0, task); err != nil {
		return journal.TaskState{}, err
	}
	return task, nil
}

// Update applies an idempotent, revision-checked update to a persistent or simple task.
func (s *TaskService) Update(id, updateID string, expectedRev uint64, mutate func(*journal.TaskState) error) (journal.TaskState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.simple[id]; ok {
		if expectedRev != t.Revision {
			return journal.TaskState{}, journal.ErrTaskRevisionConflict
		}
		updated := t
		if err := mutate(&updated); err != nil {
			return journal.TaskState{}, err
		}
		if updated.Mode == journal.TaskModePersistent {
			if s.journal == nil || !s.scope.Valid() {
				return journal.TaskState{}, errors.New("promotion requires parent journal")
			}
			updated.Revision = 1
			if updateID == "" {
				updateID = "upd-" + id + "-" + rand.Text()
			}
			if err := s.appendDurableLocked(updateID, 0, updated); err != nil {
				return journal.TaskState{}, err
			}
			delete(s.simple, id)
			return updated, nil
		}
		updated.Revision++
		s.simple[id] = updated
		return updated, nil
	}
	if s.journal == nil {
		return journal.TaskState{}, journal.ErrTaskNotFound
	}
	current, ok := s.journal.Task(id)
	if !ok {
		return journal.TaskState{}, journal.ErrTaskNotFound
	}
	next := current
	if err := mutate(&next); err != nil {
		return journal.TaskState{}, err
	}
	if current.Mode == journal.TaskModePersistent && next.Mode != journal.TaskModePersistent {
		return journal.TaskState{}, journal.ErrCannotDowngradeTask
	}
	// Preserve unresolved original input links across non-terminal updates.
	if next.Status != journal.TaskStatusCompleted && next.Status != journal.TaskStatusClosed {
		next.OriginalMsgRefs = uniqueStrings(append(slices.Clone(current.OriginalMsgRefs), next.OriginalMsgRefs...))
		next.UnresolvedInputIDs = uniqueStrings(append(slices.Clone(current.UnresolvedInputIDs), next.UnresolvedInputIDs...))
	}
	next.Revision = expectedRev + 1
	if updateID == "" {
		updateID = "upd-" + id + "-" + rand.Text()
	}
	if err := s.appendDurableLocked(updateID, expectedRev, next); err != nil {
		return journal.TaskState{}, err
	}
	return next, nil
}

// Read returns a task by ID (checking persistent authoritative store first, then simple todos).
func (s *TaskService) Read(id string) (journal.TaskState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.journal != nil {
		if t, ok := s.journal.Task(id); ok {
			return t, true
		}
	}
	t, ok := s.simple[id]
	return t, ok
}

// List returns all persistent and simple tasks in deterministic ID order.
func (s *TaskService) List() []journal.TaskState {
	s.mu.Lock()
	defer s.mu.Unlock()
	merged := make(map[string]journal.TaskState)
	for id, t := range s.simple {
		merged[id] = t
	}
	if s.journal != nil {
		for _, t := range s.journal.Tasks() {
			merged[t.ID] = t
		}
	}
	ids := make([]string, 0, len(merged))
	for id := range merged {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]journal.TaskState, 0, len(ids))
	for _, id := range ids {
		out = append(out, merged[id])
	}
	return out
}

// LinkClarification associates a late accepted user input with taskID, bumps
// InputRevision, preserves verbatim protection, and invalidates any stale review.
func (s *TaskService) LinkClarification(id, inputRecordID, requirement string) (journal.TaskState, error) {
	if strings.TrimSpace(inputRecordID) == "" {
		return journal.TaskState{}, errors.New("input record ID is required for clarification")
	}
	t, ok := s.Read(id)
	if !ok {
		return journal.TaskState{}, journal.ErrTaskNotFound
	}
	return s.Update(id, "", t.Revision, func(st *journal.TaskState) error {
		st.OriginalMsgRefs = uniqueStrings(append(st.OriginalMsgRefs, inputRecordID))
		st.UnresolvedInputIDs = uniqueStrings(append(st.UnresolvedInputIDs, inputRecordID))
		if strings.TrimSpace(requirement) != "" {
			st.Requirements = append(st.Requirements, requirement)
		}
		st.InputRevision++
		// Late clarification ALWAYS invalidates prior verification review!
		if st.Verification.Status == "passed" || st.Verification.ModelReviewed {
			st.Verification.Status = "stale"
			st.Verification.ModelReviewed = false
		}
		return nil
	})
}

// Archive transitions a task to archived while preserving all unresolved original links.
func (s *TaskService) Archive(id string) (journal.TaskState, error) {
	t, ok := s.Read(id)
	if !ok {
		return journal.TaskState{}, journal.ErrTaskNotFound
	}
	return s.Update(id, "", t.Revision, func(st *journal.TaskState) error {
		st.Status = journal.TaskStatusArchived
		return nil
	})
}

// Pause transitions a task to paused while preserving all unresolved original links.
func (s *TaskService) Pause(id string) (journal.TaskState, error) {
	t, ok := s.Read(id)
	if !ok {
		return journal.TaskState{}, journal.ErrTaskNotFound
	}
	return s.Update(id, "", t.Revision, func(st *journal.TaskState) error {
		st.Status = journal.TaskStatusPaused
		return nil
	})
}

// Reassign transfers task ownership via explicit cross-session handover (no second
// writer) while preserving all unresolved original links and incrementing Generation.
func (s *TaskService) Reassign(id, newSessionID, newAgentID string) (journal.TaskState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.journal == nil {
		return journal.TaskState{}, errors.New("reassignment requires durable journal")
	}
	current, ok := s.journal.Task(id)
	if !ok {
		return journal.TaskState{}, journal.ErrTaskNotFound
	}
	prevOwner := current.OwnerSessionID + ":" + current.OwnerAgentID
	next := current
	next.HandoverFrom = prevOwner
	next.OwnerSessionID = newSessionID
	next.OwnerAgentID = newAgentID
	next.Revision = current.Revision + 1
	next.Generation = current.Generation + 1
	// Unresolved inputs MUST survive reassignment!
	next.OriginalMsgRefs = slices.Clone(current.OriginalMsgRefs)
	next.UnresolvedInputIDs = slices.Clone(current.UnresolvedInputIDs)
	handoverScope := journal.RecordScope{
		SessionID: newSessionID,
		TaskID:    s.scope.TaskID,
		AgentID:   newAgentID,
	}
	updateID := "handover-" + id + "-" + rand.Text()
	if err := s.journal.AppendTaskUpdate(handoverScope, "task-"+updateID, journal.TaskUpdate{
		UpdateID:         updateID,
		ExpectedRevision: current.Revision,
		Task:             next,
	}); err != nil {
		return journal.TaskState{}, err
	}
	_ = s.journal.WriteTaskSnapshot()
	return next, nil
}

// Reopen restores a paused/archived task to open and recovers every verbatim
// original user message from the journal. If any original message cannot be
// restored, it stops for reconciliation instead of proceeding without requirements.
func (s *TaskService) Reopen(id string) (*ReopenedTask, error) {
	t, ok := s.Read(id)
	if !ok {
		return nil, journal.ErrTaskNotFound
	}
	restored := make(map[string]string, len(t.OriginalMsgRefs))
	if s.journal != nil {
		for _, ref := range uniqueStrings(append(slices.Clone(t.OriginalMsgRefs), t.UnresolvedInputIDs...)) {
			text, err := s.journal.ReadAcceptedInput(t.OwnerSessionID, t.OwnerAgentID, ref)
			if err != nil && t.HandoverFrom != "" {
				if prevSess, prevAgent, ok := strings.Cut(t.HandoverFrom, ":"); ok {
					text, err = s.journal.ReadAcceptedInput(prevSess, prevAgent, ref)
				}
			}
			if err != nil {
				return nil, fmt.Errorf("%w: missing or unreadable original input %q", ErrReopenReconciliationRequired, ref)
			}
			restored[ref] = text
		}
	}
	reopened, err := s.Update(id, "", t.Revision, func(st *journal.TaskState) error {
		st.Status = journal.TaskStatusOpen
		st.Generation++
		if st.Verification.Status == "passed" {
			st.Verification.Status = "stale"
			st.Verification.ModelReviewed = false
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &ReopenedTask{Task: reopened, OriginalMessages: restored}, nil
}

// CloseByUser records explicit user closure or supersession, releasing active
// protection on unresolved links while preserving original records in the journal.
func (s *TaskService) CloseByUser(id, reason string) (journal.TaskState, error) {
	t, ok := s.Read(id)
	if !ok {
		return journal.TaskState{}, journal.ErrTaskNotFound
	}
	return s.Update(id, "", t.Revision, func(st *journal.TaskState) error {
		st.Status = journal.TaskStatusClosed
		st.CloseReason = nonEmpty(reason, "closed by user")
		st.UnresolvedInputIDs = nil // Explicitly authorized release; OriginalMsgRefs remain preserved!
		return nil
	})
}

// Complete enforces atomic completion vs acceptance and runs the deterministic
// verification gate before completing a simple or persistent/complex task.
func (s *TaskService) Complete(check CompletionCheck) (journal.TaskState, error) {
	if check.Cancelled || len(check.UndrainedInputs) > 0 {
		return journal.TaskState{}, fmt.Errorf("%w: cancelled=%v undrained=%d", ErrUndrainedInputs, check.Cancelled, len(check.UndrainedInputs))
	}
	var completed journal.TaskState
	runCheck := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()

		// Atomic completion vs acceptance: reject if a newer accepted input arrived!
		if s.journal != nil && check.ObservedInputSeq > 0 {
			if latest := s.journal.LatestAcceptedInputSequence(s.scope.SessionID, s.scope.AgentID); latest > check.ObservedInputSeq {
				return fmt.Errorf("%w: accepted input seq %d arrived after observed seq %d", ErrStaleCompletionReplan, latest, check.ObservedInputSeq)
			}
		}

		// Simple task path: requires committed successful answer, current generation & input rev, no uncertain ops.
		if simple, ok := s.simple[check.TaskID]; ok {
			var reasons []string
			if check.ExpectedRevision != 0 && check.ExpectedRevision != simple.Revision {
				reasons = append(reasons, fmt.Sprintf("stale task revision %d != %d", check.ExpectedRevision, simple.Revision))
			}
			if check.ExpectedGeneration != 0 && check.ExpectedGeneration != simple.Generation {
				reasons = append(reasons, fmt.Sprintf("stale generation %d != %d", check.ExpectedGeneration, simple.Generation))
			}
			if check.ExpectedInputRevision != 0 && check.ExpectedInputRevision != simple.InputRevision {
				reasons = append(reasons, fmt.Sprintf("stale input revision %d != %d", check.ExpectedInputRevision, simple.InputRevision))
			}
			if strings.TrimSpace(check.Summary) == "" {
				reasons = append(reasons, "simple task completion requires a committed successful answer")
			}
			if s.journal != nil && len(s.journal.UncertainOperations()) > 0 {
				reasons = append(reasons, "uncertain operations remain unresolved")
			}
			if len(reasons) > 0 {
				return &IncompleteCompletionError{TaskID: check.TaskID, Reasons: reasons}
			}
			simple.Status = journal.TaskStatusCompleted
			simple.Revision++
			simple.UnresolvedInputIDs = nil
			simple.Verification = journal.TaskVerification{
				Status:        "passed",
				TaskRevision:  simple.Revision,
				InputRevision: simple.InputRevision,
				Summary:       check.Summary,
				ModelReviewed: check.ModelReviewed,
			}
			s.simple[check.TaskID] = simple
			completed = simple
			return nil
		}

		if s.journal == nil {
			return journal.ErrTaskNotFound
		}
		task, ok := s.journal.Task(check.TaskID)
		if !ok {
			return journal.ErrTaskNotFound
		}

		// Complex / persistent task deterministic verification gate!
		var reasons []string
		if !check.ModelReviewed {
			reasons = append(reasons, "model verification review of verbatim requirements and evidence is required")
		}
		if check.ExpectedRevision != task.Revision {
			reasons = append(reasons, fmt.Sprintf("stale task revision %d (current %d)", check.ExpectedRevision, task.Revision))
		}
		if check.ExpectedInputRevision != task.InputRevision {
			reasons = append(reasons, fmt.Sprintf("stale input revision %d (current %d); late clarification invalidated review", check.ExpectedInputRevision, task.InputRevision))
		}
		if check.ExpectedGeneration != task.Generation {
			reasons = append(reasons, fmt.Sprintf("stale generation %d (current %d)", check.ExpectedGeneration, task.Generation))
		}
		for _, c := range task.Conflicts {
			if !c.Resolved {
				reasons = append(reasons, fmt.Sprintf("unresolved conflict %q: %s", c.ID, c.Summary))
			}
		}
		for _, wi := range task.WorkItems {
			if wi.Status != "done" {
				reasons = append(reasons, fmt.Sprintf("work item %q (%s) is %s", wi.ID, wi.Title, wi.Status))
			}
		}
		if ops := s.journal.UncertainOperations(); len(ops) > 0 {
			reasons = append(reasons, fmt.Sprintf("unresolved uncertain operations: %s", strings.Join(ops, ", ")))
		}
		allEvidence := uniqueStrings(append(slices.Clone(task.EvidenceRefs), check.EvidenceRefs...))
		if len(task.AcceptanceCriteria) > 0 && len(allEvidence) == 0 {
			reasons = append(reasons, "acceptance criteria require verified evidence references")
		}
		for _, ref := range allEvidence {
			if !s.evidenceRefValidLocked(ref) {
				reasons = append(reasons, fmt.Sprintf("evidence reference %q is missing, expired, or unauthorized", ref))
			}
		}
		if len(reasons) > 0 {
			return &IncompleteCompletionError{TaskID: check.TaskID, Reasons: reasons}
		}

		next := task
		next.Status = journal.TaskStatusCompleted
		next.Revision = task.Revision + 1
		next.EvidenceRefs = allEvidence
		next.UnresolvedInputIDs = nil // Authorized release upon verified completion; OriginalMsgRefs remain preserved!
		next.Verification = journal.TaskVerification{
			Status:        "passed",
			TaskRevision:  next.Revision,
			InputRevision: next.InputRevision,
			EvidenceRefs:  allEvidence,
			Summary:       check.Summary,
			ModelReviewed: true,
		}
		updateID := "complete-" + task.ID + "-" + rand.Text()
		if err := s.appendDurableLocked(updateID, task.Revision, next); err != nil {
			return err
		}
		completed = next
		return nil
	}

	var err error
	if s.journal != nil {
		err = s.journal.WithOrderLock(runCheck)
	} else {
		err = runCheck()
	}
	return completed, err
}

func (s *TaskService) evidenceRefValidLocked(ref string) bool {
	if s.journal == nil || ref == "" {
		return false
	}
	if _, ok := s.journal.Lookup(s.scope, ref); ok {
		return true
	}
	if _, err := s.journal.ReadPrivateArtifactByID(s.scope, ref); err == nil {
		return true
	}
	return false
}

func (s *TaskService) appendDurableLocked(updateID string, expectedRev uint64, task journal.TaskState) error {
	if err := s.journal.AppendTaskUpdate(s.scope, "task-"+updateID, journal.TaskUpdate{
		UpdateID:         updateID,
		ExpectedRevision: expectedRev,
		Task:             task,
	}); err != nil {
		return err
	}
	_ = s.journal.WriteTaskSnapshot()
	return nil
}

// ReleaseTaskProtection releases ProtectionHard -> ProtectionOrdinary in the
// active projection ONLY for original user inputs whose owning task reached
// verified completion or explicit user closure, and that are NOT still referenced
// as unresolved by any other open/paused/archived task. Original durable records
// in the journal remain preserved.
func (e *Engine) ReleaseTaskProtection(taskID string, svc *TaskService) (int, error) {
	if svc == nil {
		return 0, errors.New("task service is required for protection release")
	}
	task, ok := svc.Read(taskID)
	if !ok {
		return 0, journal.ErrTaskNotFound
	}
	if task.Status != journal.TaskStatusCompleted && task.Status != journal.TaskStatusClosed {
		return 0, fmt.Errorf("cannot release protection for task %q in status %q", taskID, task.Status)
	}
	if task.Status == journal.TaskStatusCompleted && task.Verification.Status != "passed" {
		return 0, fmt.Errorf("cannot release protection for unverified task %q", taskID)
	}
	if len(task.UnresolvedInputIDs) > 0 {
		return 0, fmt.Errorf("task %q still has unresolved input links", taskID)
	}

	// Ensure no other non-closed task still holds an unresolved reference to these inputs.
	stillHeld := make(map[string]bool)
	for _, other := range svc.List() {
		if other.ID == taskID {
			continue
		}
		if other.Status == journal.TaskStatusCompleted || other.Status == journal.TaskStatusClosed {
			continue
		}
		for _, ref := range other.UnresolvedInputIDs {
			stillHeld[ref] = true
		}
		for _, ref := range other.OriginalMsgRefs {
			stillHeld[ref] = true
		}
	}

	releaseSet := make(map[string]bool, len(task.OriginalMsgRefs))
	for _, ref := range task.OriginalMsgRefs {
		if !stillHeld[ref] {
			releaseSet[ref] = true
		}
	}
	released := 0
	for i := range e.items {
		it := &e.items[i]
		if it.Kind == ItemUserInput && it.Protection == ProtectionHard && releaseSet[it.RecoveryRef] {
			it.Protection = ProtectionOrdinary
			it.Version++
			released++
		}
	}
	return released, nil
}

func uniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

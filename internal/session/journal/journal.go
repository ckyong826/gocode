package journal

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
)

var (
	ErrNotFound           = errors.New("record or artifact not found")
	ErrQuotaExceeded      = errors.New("journal storage quota exceeded")
	ErrArtifactExpired    = errors.New("artifact expired")
	ErrUncertainState     = errors.New("operation outcome uncertain; reconcile before continuing")
	ErrStaleOperation     = errors.New("stale operation precondition or generation")
	ErrCorruptJournal     = errors.New("corrupt journal record")
	ErrUnsupportedVersion = errors.New("unsupported journal schema version")
)

// File abstracts the active journal file handle for deterministic fault
// injection in tests while using *os.File in production.
type File interface {
	io.Reader
	io.Writer
	io.Seeker
	io.Closer
	Stat() (os.FileInfo, error)
	Sync() error
	Truncate(size int64) error
}

// Clock supplies timestamps for deterministic testing.
type Clock func() time.Time

// Options configures opening or creating a private per-agent v2 journal.
type Options struct {
	Dir        string
	Workspace  string
	SessionID  string
	AgentID    string
	SourceV1ID string
	Limits     Limits
	Clock      Clock
}

// AuthScope restricts direct record and artifact lookups to the caller's
// authorized session and agent boundary.
type AuthScope struct {
	SessionID string
	AgentID   string
}

// OperationIntentRequest describes an immutable authorized operation before it
// starts executing.
type OperationIntentRequest struct {
	TaskID          string
	OperationID     string
	ToolName        string
	ArgumentsJSON   string
	GuidanceVersion string
	Generation      uint64
	ReadOnly        bool
}

// StartPrecondition rechecks cancellation, generation, identity, and guidance
// version immediately before persisting a durable operation start.
type StartPrecondition struct {
	ExpectedGeneration      uint64
	ExpectedGuidanceVersion string
	ExpectedToolName        string
	ExpectedArgumentsJSON   string
}

// ProtectedInput holds an accepted unresolved user prompt preserved verbatim.
type ProtectedInput struct {
	RecordID string
	TaskID   string
	Sequence uint64
	Prompt   string
}

// ArtifactMeta describes a persisted offloaded artifact.
type ArtifactMeta struct {
	ID      string
	Bytes   int64
	SHA256  string
	Created time.Time
}

// Page holds a bounded slice of portable record views for pagination.
type Page struct {
	Items      []PortableView
	NextCursor uint64
	HasMore    bool
}

// SearchResult holds bounded portable hits returned by Search.
type SearchResult struct {
	Hits      []PortableView
	Truncated bool
}

// ProjectionCommitInput captures the durable fields of an atomic projection
// commit persisted before activation.
type ProjectionCommitInput struct {
	BaseRevision      uint64
	Revision          uint64
	SourceCursor      uint64
	ArtifactID        string
	ProtectedIDs      []string
	PendingIDs        []string
	AppliedDeliveries []string
	SatisfiedScheds   []string
	Reason            string
}

// CompactionEpisodeInput captures durable compaction episode telemetry across
// restarts and provider switches.
type CompactionEpisodeInput struct {
	EpisodeID        string
	Status           string
	Attempts         int
	NoProgressCycles int
	SourceCursor     uint64
	ProtectedIDs     []string
	Reason           string
}

type recordLoc struct {
	recordID string
	sequence uint64
	offset   int64
	length   int64
}

type opTracker struct {
	intent   Record
	started  bool
	finished bool
	state    OperationState
}

// Journal is a private per-agent JSONL v2 log with owner-aware locking,
// in-memory ID/offset indexing, verbatim user-input protection, artifact
// quotas/pinning, and uncertain-effect tracking.
type Journal struct {
	mu          sync.Mutex
	dir         string
	agentDir    string
	logPath     string
	artifactDir string
	lockPath    string
	workspace   string
	sessionID   string
	agentID     string
	limits      Limits
	clock       Clock

	file      File
	fileSize  int64
	nextSeq   uint64
	broken    bool
	uncertain bool

	byID      map[string]recordLoc
	ordered   []recordLoc
	protected []ProtectedInput
	ops       map[string]*opTracker

	artifacts        map[string]int64
	artifactBytes    int64
	pins             map[string]map[string]bool
	expiredArtifacts map[string]bool
	ledgerRecords    []Record
	latestCommit     *Record
	episodes         []Record
}

// Open creates or reopens a private per-agent v2 journal under an exclusive
// owner-aware lock and rebuilds its in-memory index and recovery state.
func Open(opts Options) (*Journal, error) {
	if !ValidID(opts.SessionID) || !ValidID(opts.AgentID) {
		return nil, errors.New("invalid session or agent ID")
	}
	if strings.TrimSpace(opts.Workspace) == "" || strings.TrimSpace(opts.Dir) == "" {
		return nil, errors.New("journal directory and workspace are required")
	}
	limits := opts.Limits
	if limits == (Limits{}) {
		limits = DefaultLimits()
	}
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	clock := opts.Clock
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	workspace, err := canonicalPath(opts.Workspace)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace: %w", err)
	}
	if err := ensurePrivateDir(opts.Dir); err != nil {
		return nil, err
	}
	agentDir := filepath.Join(opts.Dir, opts.SessionID, opts.AgentID)
	if err := ensurePrivateDir(filepath.Dir(agentDir)); err != nil {
		return nil, err
	}
	if err := ensurePrivateDir(agentDir); err != nil {
		return nil, err
	}
	artifactDir := filepath.Join(agentDir, "artifacts")
	if err := ensurePrivateDir(artifactDir); err != nil {
		return nil, err
	}

	lockPath := filepath.Join(agentDir, "agent.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, errors.New("journal locked or unavailable")
	}
	_, _ = fmt.Fprintf(lockFile, "pid=%d\nsession=%s\nagent=%s\n", os.Getpid(), opts.SessionID, opts.AgentID)
	_ = lockFile.Close()

	j := &Journal{
		dir:              opts.Dir,
		agentDir:         agentDir,
		logPath:          filepath.Join(agentDir, "journal.v2.jsonl"),
		artifactDir:      artifactDir,
		lockPath:         lockPath,
		workspace:        workspace,
		sessionID:        opts.SessionID,
		agentID:          opts.AgentID,
		limits:           limits,
		clock:            clock,
		byID:             make(map[string]recordLoc),
		ops:              make(map[string]*opTracker),
		artifacts:        make(map[string]int64),
		pins:             make(map[string]map[string]bool),
		expiredArtifacts: make(map[string]bool),
	}
	ok := false
	defer func() {
		if !ok {
			_ = j.Close()
		}
	}()

	existed := false
	if info, err := os.Lstat(j.logPath); err == nil {
		if !info.Mode().IsRegular() || !isPrivateMode(info) {
			return nil, errors.New("journal file must be a private regular file")
		}
		existed = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	f, err := os.OpenFile(j.logPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	j.file = f

	if err := j.scanArtifacts(); err != nil {
		return nil, err
	}
	if existed {
		if err := j.rebuildIndex(); err != nil {
			return nil, err
		}
	} else {
		_, err := j.appendLocked(Record{
			Kind:       KindHeader,
			Origin:     protocol.OriginLocal,
			Workspace:  workspace,
			SourceV1ID: opts.SourceV1ID,
		})
		if err != nil {
			return nil, err
		}
	}

	ok = true
	return j, nil
}

// Close releases the underlying file handle and owner-aware lock.
func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	var err error
	if j.file != nil {
		err = j.file.Close()
		j.file = nil
	}
	if j.lockPath != "" {
		if rmErr := os.Remove(j.lockPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			err = errors.Join(err, rmErr)
		}
		j.lockPath = ""
	}
	return err
}

// SessionID returns the journal's owning session ID.
func (j *Journal) SessionID() string { return j.sessionID }

// AgentID returns the journal's owning agent ID.
func (j *Journal) AgentID() string { return j.agentID }

// LogPath returns the path to the active v2 JSONL file.
func (j *Journal) LogPath() string { return j.logPath }

// NextSequence returns the highest persisted monotonic sequence number.
func (j *Journal) NextSequence() uint64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.nextSeq
}

// WrapFile wraps the active file handle for fault-injection tests without
// leaking the underlying OS descriptor (required for Windows TempDir cleanup).
func (j *Journal) WrapFile(fn func(File) File) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.file != nil && fn != nil {
		j.file = fn(j.file)
	}
}

// Uncertain reports whether an operation outcome failed to persist after a
// durable start and requires reconciliation.
func (j *Journal) Uncertain() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.uncertain
}

// UncertainOperations returns sorted operation IDs with uncertain outcomes.
func (j *Journal) UncertainOperations() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var ids []string
	for id, tr := range j.ops {
		if tr.state == StateUncertain {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// ProtectedUserInputs returns a detached copy of all accepted unresolved user
// prompts pinned verbatim.
func (j *Journal) ProtectedUserInputs() []ProtectedInput {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]ProtectedInput, len(j.protected))
	copy(out, j.protected)
	return out
}

// LatestProjectionCommit returns a detached copy of the most recent durable
// projection commit, or false if none exists.
func (j *Journal) LatestProjectionCommit() (Record, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.latestCommit == nil {
		return Record{}, false
	}
	return *j.latestCommit, true
}

// CompactionEpisodes returns a detached slice of durable compaction episode
// records persisted across restarts or provider switches.
func (j *Journal) CompactionEpisodes() []Record {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]Record, len(j.episodes))
	copy(out, j.episodes)
	return out
}

// AcceptUserInput durably persists an accepted user prompt verbatim and pins it
// immediately in the protected set.
func (j *Journal) AcceptUserInput(taskID, prompt string) (Record, error) {
	if strings.TrimSpace(prompt) == "" {
		return Record{}, errors.New("empty user input")
	}
	if taskID != "" && !ValidID(taskID) {
		return Record{}, errors.New("invalid task ID")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	r, err := j.appendLocked(Record{
		TaskID: taskID,
		Kind:   KindUserInput,
		Origin: protocol.OriginUser,
		Prompt: prompt,
	})
	if err != nil {
		return Record{}, err
	}
	j.protected = append(j.protected, ProtectedInput{
		RecordID: r.RecordID,
		TaskID:   r.TaskID,
		Sequence: r.Sequence,
		Prompt:   r.Prompt,
	})
	return r, nil
}

// RecordAssistantResponse persists a completed assistant response (never
// per-token deltas).
func (j *Journal) RecordAssistantResponse(taskID string, msg provider.Message, finish provider.FinishReason, usage provider.Usage) (Record, error) {
	if msg.Role != provider.RoleAssistant || !usage.Valid() {
		return Record{}, errors.New("invalid assistant response")
	}
	if taskID != "" && !ValidID(taskID) {
		return Record{}, errors.New("invalid task ID")
	}
	cloned := protocol.CloneMessages([]provider.Message{msg})[0]
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.appendLocked(Record{
		TaskID:       taskID,
		Kind:         KindAssistantResponse,
		Origin:       protocol.OriginModel,
		Message:      &cloned,
		FinishReason: finish,
		Usage:        usage,
	})
}

// RecordOperationIntent durably records an immutable authorized operation
// intent under the short ordering lock before approval or execution.
func (j *Journal) RecordOperationIntent(req OperationIntentRequest) (Record, error) {
	if !ValidID(req.OperationID) || strings.TrimSpace(req.ToolName) == "" {
		return Record{}, errors.New("invalid operation intent")
	}
	if req.TaskID != "" && !ValidID(req.TaskID) {
		return Record{}, errors.New("invalid task ID")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.uncertain {
		return Record{}, ErrUncertainState
	}
	if _, exists := j.ops[req.OperationID]; exists {
		return Record{}, errors.New("duplicate operation ID")
	}
	r, err := j.appendLocked(Record{
		TaskID:          req.TaskID,
		OperationID:     req.OperationID,
		Kind:            KindOperationIntent,
		Origin:          protocol.OriginLocal,
		ToolName:        req.ToolName,
		ArgumentsJSON:   req.ArgumentsJSON,
		GuidanceVersion: req.GuidanceVersion,
		Generation:      req.Generation,
		ReadOnly:        req.ReadOnly,
		State:           StateIntent,
	})
	if err != nil {
		return Record{}, err
	}
	j.ops[req.OperationID] = &opTracker{intent: r, state: StateIntent}
	return r, nil
}

// RecordOperationStart rechecks cancellation, generation, identity, and
// guidance preconditions under the short ordering lock, then syncs the durable
// start record before an external side effect begins.
func (j *Journal) RecordOperationStart(ctx context.Context, opID string, check StartPrecondition) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.uncertain {
		return Record{}, ErrUncertainState
	}
	tr, ok := j.ops[opID]
	if !ok || tr.started || tr.finished {
		return Record{}, ErrStaleOperation
	}
	if tr.intent.Generation != check.ExpectedGeneration ||
		tr.intent.GuidanceVersion != check.ExpectedGuidanceVersion ||
		tr.intent.ToolName != check.ExpectedToolName ||
		tr.intent.ArgumentsJSON != check.ExpectedArgumentsJSON {
		return Record{}, ErrStaleOperation
	}
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	r, err := j.appendLocked(Record{
		TaskID:          tr.intent.TaskID,
		OperationID:     opID,
		Kind:            KindOperationStart,
		Origin:          protocol.OriginLocal,
		ToolName:        tr.intent.ToolName,
		GuidanceVersion: tr.intent.GuidanceVersion,
		Generation:      tr.intent.Generation,
		State:           StateStarted,
	})
	if err != nil {
		return Record{}, err
	}
	tr.started = true
	tr.state = StateStarted
	return r, nil
}

// RecordOperationOutcome persists the terminal outcome of an operation. If
// persistence fails after a synced start, the operation is marked uncertain so
// the caller stops and reconciles instead of replaying or retrying.
func (j *Journal) RecordOperationOutcome(opID string, state OperationState, artifactID, reason string) (Record, error) {
	if state != StateSucceeded && state != StateFailed && state != StateCancelled && state != StateUncertain {
		return Record{}, errors.New("invalid operation outcome state")
	}
	if artifactID != "" && !ValidID(artifactID) {
		return Record{}, errors.New("invalid artifact ID")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	tr, ok := j.ops[opID]
	if !ok || tr.finished {
		return Record{}, ErrStaleOperation
	}
	if !tr.started && !tr.intent.ReadOnly && state != StateCancelled {
		return Record{}, errors.New("effectful operation cannot record outcome without durable start")
	}
	r, err := j.appendLocked(Record{
		TaskID:      tr.intent.TaskID,
		OperationID: opID,
		Kind:        KindOperationOutcome,
		Origin:      protocol.OriginTool,
		ToolName:    tr.intent.ToolName,
		State:       state,
		ArtifactID:  artifactID,
		Reason:      reason,
		Uncertain:   state == StateUncertain,
	})
	if err != nil {
		if tr.started {
			tr.state = StateUncertain
			j.uncertain = true
			if artifactID != "" {
				j.pinLocked(artifactID, "uncertain:"+opID)
			}
			return Record{}, errors.Join(ErrUncertainState, err)
		}
		return Record{}, err
	}
	tr.finished = true
	tr.state = state
	if state == StateUncertain {
		j.uncertain = true
		if artifactID != "" {
			j.pinLocked(artifactID, "uncertain:"+opID)
		}
	}
	return r, nil
}

// RecordProjectionCommit durably persists an atomic projection revision commit
// before the context engine activates it in memory.
func (j *Journal) RecordProjectionCommit(in ProjectionCommitInput) (Record, error) {
	if in.Revision == 0 {
		return Record{}, errors.New("projection revision must be positive")
	}
	if in.ArtifactID != "" && !ValidID(in.ArtifactID) {
		return Record{}, errors.New("invalid projection artifact ID")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	r, err := j.appendLocked(Record{
		Kind:              KindProjectionCommit,
		Origin:            protocol.OriginLocal,
		BaseRevision:      in.BaseRevision,
		Revision:          in.Revision,
		SourceCursor:      in.SourceCursor,
		ArtifactID:        in.ArtifactID,
		ProtectedIDs:      append([]string(nil), in.ProtectedIDs...),
		PendingIDs:        append([]string(nil), in.PendingIDs...),
		AppliedDeliveries: append([]string(nil), in.AppliedDeliveries...),
		SatisfiedScheds:   append([]string(nil), in.SatisfiedScheds...),
		Reason:            in.Reason,
	})
	if err != nil {
		return Record{}, err
	}
	cp := r
	j.latestCommit = &cp
	if in.ArtifactID != "" {
		j.pinLocked(in.ArtifactID, fmt.Sprintf("projection:%d", in.Revision))
	}
	return r, nil
}

// RecordCompactionEpisode durably logs a compaction episode transition so
// suppression and no-progress counters survive restarts and provider switches.
func (j *Journal) RecordCompactionEpisode(in CompactionEpisodeInput) (Record, error) {
	if !ValidID(in.EpisodeID) {
		return Record{}, errors.New("invalid compaction episode ID")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	r, err := j.appendLocked(Record{
		Kind:             KindCompactionEpisode,
		Origin:           protocol.OriginLocal,
		EpisodeID:        in.EpisodeID,
		EpisodeStatus:    in.Status,
		EpisodeAttempts:  in.Attempts,
		NoProgressCycles: in.NoProgressCycles,
		SourceCursor:     in.SourceCursor,
		ProtectedIDs:     append([]string(nil), in.ProtectedIDs...),
		Reason:           in.Reason,
	})
	if err != nil {
		return Record{}, err
	}
	j.episodes = append(j.episodes, r)
	return r, nil
}

// RecordRecovery appends an explicit recovery or reconciliation event.
func (j *Journal) RecordRecovery(taskID, opID, reason string, uncertain bool) (Record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	r, err := j.appendLocked(Record{
		TaskID:      taskID,
		OperationID: opID,
		Kind:        KindRecovery,
		Origin:      protocol.OriginLocal,
		Reason:      reason,
		Uncertain:   uncertain,
	})
	if err != nil {
		return Record{}, err
	}
	if uncertain {
		j.uncertain = true
	}
	return r, nil
}

// RecordTerminal appends a terminal turn or task event.
func (j *Journal) RecordTerminal(taskID, reason string) (Record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.appendLocked(Record{
		TaskID: taskID,
		Kind:   KindTerminal,
		Origin: protocol.OriginLocal,
		Reason: reason,
	})
}

// Lookup performs a direct indexed lookup of recordID within scope, applying
// the portable allowlist. Unauthorized lookups return ErrNotFound without
// disclosing whether the record exists.
func (j *Journal) Lookup(scope AuthScope, recordID string) (PortableView, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.authorizedLocked(scope) || !ValidID(recordID) {
		return PortableView{}, ErrNotFound
	}
	loc, ok := j.byID[recordID]
	if !ok {
		return PortableView{}, ErrNotFound
	}
	rec, err := j.readAtLocked(loc)
	if err != nil {
		return PortableView{}, err
	}
	return ProjectPortable(rec), nil
}

// List returns bounded portable record views with Sequence > afterSeq.
// Responses are capped at limits.PageBytes (default 64 KiB).
func (j *Journal) List(scope AuthScope, afterSeq uint64, maxBytes int) (Page, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.authorizedLocked(scope) {
		return Page{}, ErrNotFound
	}
	budget := j.limits.PageBytes
	if maxBytes > 0 && maxBytes < budget {
		budget = maxBytes
	}
	var page Page
	used := 2 // JSON array brackets
	for i, loc := range j.ordered {
		if loc.sequence <= afterSeq {
			continue
		}
		rec, err := j.readAtLocked(loc)
		if err != nil {
			return Page{}, err
		}
		view := ProjectPortable(rec)
		raw, err := json.Marshal(view)
		if err != nil {
			return Page{}, err
		}
		needed := len(raw) + 1
		if len(page.Items) > 0 && used+needed > budget {
			page.HasMore = true
			break
		}
		if len(page.Items) == 0 && needed > budget {
			view.Prompt = truncateUTF8(view.Prompt, max(0, budget/4))
			if view.Message != nil {
				for k := range view.Message.Content {
					view.Message.Content[k].Text = truncateUTF8(view.Message.Content[k].Text, max(0, budget/4))
					view.Message.Content[k].Result.Content = truncateUTF8(view.Message.Content[k].Result.Content, max(0, budget/4))
				}
			}
			page.Items = append(page.Items, view)
			page.NextCursor = view.Sequence
			page.HasMore = i+1 < len(j.ordered)
			break
		}
		page.Items = append(page.Items, view)
		page.NextCursor = view.Sequence
		used += needed
	}
	return page, nil
}

// Search performs a bounded case-insensitive substring search over portable
// fields, capped at limits.MaxSearchHits (50) and limits.PageBytes (64 KiB).
// Unauthorized callers receive uniform ErrNotFound.
func (j *Journal) Search(scope AuthScope, query string, maxHits, maxBytes int) (SearchResult, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.authorizedLocked(scope) {
		return SearchResult{}, ErrNotFound
	}
	needle := strings.ToLower(strings.TrimSpace(query))
	if needle == "" {
		return SearchResult{}, nil
	}
	hitLimit := j.limits.MaxSearchHits
	if maxHits > 0 && maxHits < hitLimit {
		hitLimit = maxHits
	}
	byteLimit := j.limits.PageBytes
	if maxBytes > 0 && maxBytes < byteLimit {
		byteLimit = maxBytes
	}
	var res SearchResult
	used := 2
	for _, loc := range j.ordered {
		rec, err := j.readAtLocked(loc)
		if err != nil {
			return SearchResult{}, err
		}
		view := ProjectPortable(rec)
		if !portableMatches(view, needle) {
			continue
		}
		raw, err := json.Marshal(view)
		if err != nil {
			return SearchResult{}, err
		}
		if len(res.Hits) >= hitLimit || (len(res.Hits) > 0 && used+len(raw)+1 > byteLimit) {
			res.Truncated = true
			break
		}
		res.Hits = append(res.Hits, view)
		used += len(raw) + 1
	}
	return res, nil
}

func portableMatches(v PortableView, needle string) bool {
	if strings.Contains(strings.ToLower(v.Prompt), needle) ||
		strings.Contains(strings.ToLower(v.Reason), needle) ||
		strings.Contains(strings.ToLower(v.ToolName), needle) {
		return true
	}
	if v.Message != nil {
		for _, b := range v.Message.Content {
			if strings.Contains(strings.ToLower(b.Text), needle) ||
				strings.Contains(strings.ToLower(b.Result.Content), needle) {
				return true
			}
		}
	}
	return false
}

// PutArtifact stores an immutable offloaded payload under quota and reserve
// limits before it can be referenced by a journal outcome or projection.
func (j *Journal) PutArtifact(owner string, data []byte) (ArtifactMeta, error) {
	size := int64(len(data))
	j.mu.Lock()
	defer j.mu.Unlock()
	if size > j.limits.MaxArtifactBytes {
		return ArtifactMeta{}, ErrQuotaExceeded
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	id := "art-" + digest[:32]
	if existing, ok := j.artifacts[id]; ok {
		if owner != "" {
			j.pinLocked(id, owner)
		}
		return ArtifactMeta{ID: id, Bytes: existing, SHA256: digest, Created: j.clock()}, nil
	}
	usableQuota := j.limits.ArtifactQuotaBytes - j.limits.CleanupReserveBytes
	if j.artifactBytes+size > usableQuota {
		return ArtifactMeta{}, ErrQuotaExceeded
	}
	if j.fileSize+j.artifactBytes+size > j.limits.RootStorageBytes-j.limits.CleanupReserveBytes {
		return ArtifactMeta{}, ErrQuotaExceeded
	}
	tmp, err := os.CreateTemp(j.artifactDir, ".art-*")
	if err != nil {
		return ArtifactMeta{}, err
	}
	tmpPath := tmp.Name()
	if err := os.Chmod(tmpPath, 0600); err != nil && runtime.GOOS != "windows" {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return ArtifactMeta{}, err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return ArtifactMeta{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return ArtifactMeta{}, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return ArtifactMeta{}, err
	}
	dst := filepath.Join(j.artifactDir, id+".bin")
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return ArtifactMeta{}, err
	}
	j.artifacts[id] = size
	j.artifactBytes += size
	delete(j.expiredArtifacts, id)
	if owner != "" {
		j.pinLocked(id, owner)
	}
	return ArtifactMeta{ID: id, Bytes: size, SHA256: digest, Created: j.clock()}, nil
}

// GetArtifact reads an authorized artifact payload. Unauthorized requests
// return ErrNotFound; explicitly expired artifacts return ErrArtifactExpired.
func (j *Journal) GetArtifact(scope AuthScope, artifactID string) ([]byte, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.authorizedLocked(scope) || !ValidID(artifactID) {
		return nil, ErrNotFound
	}
	if j.expiredArtifacts[artifactID] {
		return nil, ErrArtifactExpired
	}
	if _, ok := j.artifacts[artifactID]; !ok {
		return nil, ErrNotFound
	}
	path := filepath.Join(j.artifactDir, artifactID+".bin")
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, j.limits.MaxArtifactBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > j.limits.MaxArtifactBytes {
		return nil, ErrQuotaExceeded
	}
	return data, nil
}

// HasArtifact reports whether artifactID currently exists on disk (not expired).
func (j *Journal) HasArtifact(artifactID string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.expiredArtifacts[artifactID] {
		return false
	}
	_, ok := j.artifacts[artifactID]
	return ok
}

// HasRecord reports whether recordID exists in the journal index.
func (j *Journal) HasRecord(recordID string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	_, ok := j.byID[recordID]
	return ok
}

// PinArtifact marks an artifact as reachable from a live task, projection, or
// uncertain operation so SweepArtifacts cannot reclaim it.
func (j *Journal) PinArtifact(artifactID, owner string) {
	if !ValidID(artifactID) || owner == "" {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.pinLocked(artifactID, owner)
}

// UnpinArtifact removes a single owner pin from an artifact.
func (j *Journal) UnpinArtifact(artifactID, owner string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if owners, ok := j.pins[artifactID]; ok {
		delete(owners, owner)
		if len(owners) == 0 {
			delete(j.pins, artifactID)
		}
	}
}

// SweepArtifacts deletes all unpinned artifacts and marks their references
// explicitly expired.
func (j *Journal) SweepArtifacts() (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	var candidates []string
	for id := range j.artifacts {
		if len(j.pins[id]) == 0 {
			candidates = append(candidates, id)
		}
	}
	sort.Strings(candidates)
	removed := 0
	for _, id := range candidates {
		path := filepath.Join(j.artifactDir, id+".bin")
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		j.artifactBytes -= j.artifacts[id]
		delete(j.artifacts, id)
		j.expiredArtifacts[id] = true
		removed++
	}
	return removed, nil
}

func (j *Journal) pinLocked(artifactID, owner string) {
	owners := j.pins[artifactID]
	if owners == nil {
		owners = make(map[string]bool)
		j.pins[artifactID] = owners
	}
	owners[owner] = true
}

func (j *Journal) authorizedLocked(scope AuthScope) bool {
	return scope.SessionID == j.sessionID && scope.AgentID == j.agentID
}

func (j *Journal) appendLocked(r Record) (Record, error) {
	if j.broken || j.file == nil {
		return Record{}, errors.New("journal unavailable")
	}
	r.Version = FormatVersion
	r.Sequence = j.nextSeq + 1
	r.SessionID = j.sessionID
	r.AgentID = j.agentID
	if r.RecordID == "" {
		r.RecordID = newID("rec")
	}
	if r.Time.IsZero() {
		r.Time = j.clock()
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return Record{}, err
	}
	raw = append(raw, '\n')
	if int64(len(raw)) > j.limits.MaxEventBytes {
		return Record{}, ErrQuotaExceeded
	}
	limit := j.limits.AgentLogBytes
	rootLimit := j.limits.RootStorageBytes
	if r.Kind != KindTerminal && r.Kind != KindRecovery {
		limit -= j.limits.CleanupReserveBytes
		rootLimit -= j.limits.CleanupReserveBytes
	}
	if j.fileSize+int64(len(raw)) > limit || j.fileSize+j.artifactBytes+int64(len(raw)) > rootLimit {
		return Record{}, ErrQuotaExceeded
	}
	offset := j.fileSize
	if _, err := j.file.Seek(0, io.SeekEnd); err != nil {
		return Record{}, err
	}
	n, writeErr := j.file.Write(raw)
	if writeErr != nil || n != len(raw) {
		j.broken = true
		if writeErr == nil {
			writeErr = io.ErrShortWrite
		}
		return Record{}, writeErr
	}
	if err := j.file.Sync(); err != nil {
		j.broken = true
		return Record{}, err
	}
	j.fileSize += int64(len(raw))
	j.nextSeq = r.Sequence
	loc := recordLoc{
		recordID: r.RecordID,
		sequence: r.Sequence,
		offset:   offset,
		length:   int64(len(raw)),
	}
	j.byID[r.RecordID] = loc
	j.ordered = append(j.ordered, loc)
	if r.Kind == KindBudgetCharge {
		j.ledgerRecords = append(j.ledgerRecords, r)
	}
	return r, nil
}

func (j *Journal) readAtLocked(loc recordLoc) (Record, error) {
	if j.file == nil {
		return Record{}, errors.New("journal closed")
	}
	if _, err := j.file.Seek(loc.offset, io.SeekStart); err != nil {
		return Record{}, err
	}
	buf := make([]byte, loc.length)
	if _, err := io.ReadFull(j.file, buf); err != nil {
		return Record{}, err
	}
	return DecodeRecord(bytes.TrimRight(buf, "\r\n"))
}

func (j *Journal) rebuildIndex() error {
	if _, err := j.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(j.file, j.limits.AgentLogBytes+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > j.limits.AgentLogBytes {
		return ErrQuotaExceeded
	}
	var offset int64
	var validEnd int64
	tornTail := false
	for offset < int64(len(data)) {
		nl := bytes.IndexByte(data[offset:], '\n')
		if nl < 0 {
			tornTail = true
			break
		}
		lineLen := int64(nl + 1)
		line := bytes.TrimRight(data[offset:offset+int64(nl)], "\r")
		rec, err := DecodeRecord(line)
		if err != nil {
			return err
		}
		if rec.SessionID != j.sessionID || rec.AgentID != j.agentID {
			return ErrCorruptJournal
		}
		if rec.Sequence != j.nextSeq+1 {
			return ErrCorruptJournal
		}
		if rec.Sequence == 1 {
			if rec.Kind != KindHeader || rec.Workspace != j.workspace {
				return ErrCorruptJournal
			}
		}
		loc := recordLoc{
			recordID: rec.RecordID,
			sequence: rec.Sequence,
			offset:   offset,
			length:   lineLen,
		}
		if _, dup := j.byID[rec.RecordID]; dup {
			return ErrCorruptJournal
		}
		j.byID[rec.RecordID] = loc
		j.ordered = append(j.ordered, loc)
		j.nextSeq = rec.Sequence
		j.applyRecoveredLocked(rec)
		offset += lineLen
		validEnd = offset
	}
	if j.nextSeq == 0 {
		return ErrCorruptJournal
	}
	if tornTail {
		if err := j.file.Truncate(validEnd); err != nil {
			return err
		}
		if err := j.file.Sync(); err != nil {
			return err
		}
	}
	j.fileSize = validEnd
	if tornTail {
		if _, err := j.appendLocked(Record{
			Kind:   KindRecovery,
			Origin: protocol.OriginLocal,
			Reason: "truncated torn tail on open",
		}); err != nil {
			return err
		}
	}
	for id, tr := range j.ops {
		if tr.started && !tr.finished {
			tr.state = StateUncertain
			j.uncertain = true
			if tr.intent.ArtifactID != "" {
				j.pinLocked(tr.intent.ArtifactID, "uncertain:"+id)
			}
		}
	}
	return nil
}

func (j *Journal) applyRecoveredLocked(rec Record) {
	switch rec.Kind {
	case KindUserInput:
		j.protected = append(j.protected, ProtectedInput{
			RecordID: rec.RecordID,
			TaskID:   rec.TaskID,
			Sequence: rec.Sequence,
			Prompt:   rec.Prompt,
		})
	case KindOperationIntent:
		j.ops[rec.OperationID] = &opTracker{intent: rec, state: StateIntent}
	case KindOperationStart:
		if tr, ok := j.ops[rec.OperationID]; ok {
			tr.started = true
			tr.state = StateStarted
		}
	case KindOperationOutcome:
		if tr, ok := j.ops[rec.OperationID]; ok {
			tr.finished = true
			tr.state = rec.State
		}
		if rec.State == StateUncertain || rec.Uncertain {
			j.uncertain = true
			if rec.ArtifactID != "" {
				j.pinLocked(rec.ArtifactID, "uncertain:"+rec.OperationID)
			}
		}
	case KindBudgetCharge:
		j.ledgerRecords = append(j.ledgerRecords, rec)
	case KindProjectionCommit:
		cp := rec
		j.latestCommit = &cp
		if rec.ArtifactID != "" {
			j.pinLocked(rec.ArtifactID, fmt.Sprintf("projection:%d", rec.Revision))
		}
	case KindCompactionEpisode:
		j.episodes = append(j.episodes, rec)
	case KindRecovery:
		if rec.Uncertain {
			j.uncertain = true
		}
	}
}

func (j *Journal) scanArtifacts() error {
	entries, err := os.ReadDir(j.artifactDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".bin") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".bin")
		if !ValidID(id) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		j.artifacts[id] = info.Size()
		j.artifactBytes += info.Size()
	}
	return nil
}

func canonicalPath(p string) (string, error) {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	return filepath.Abs(resolved)
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !isPrivateMode(info) {
		return errors.New("journal directory must be private (0700)")
	}
	return nil
}

func isPrivateMode(info os.FileInfo) bool {
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode().Perm()&0077 == 0
}

func newID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	b := []byte(s[:maxBytes])
	for len(b) > 0 && (b[len(b)-1]&0xC0) == 0x80 {
		b = b[:len(b)-1]
	}
	if len(b) > 0 && b[len(b)-1] >= 0x80 {
		b = b[:len(b)-1]
	}
	return string(b)
}

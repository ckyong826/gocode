package journal

import (
	"encoding/json"
	"strings"
)

const maxRecordPage = 50
const maxPortablePageBytes = 64 << 10
const maxPortableID = 128 // Leaves room for worst-case JSON escaping under the 64 KiB page limit.

// RecordScope comes from the caller's authorized context, never from lookup arguments.
type RecordScope struct {
	SessionID string
	TaskID    string
	AgentID   string
}

type PortableRecord struct {
	ID            string           `json:"id"`
	Kind          RecordKind       `json:"kind"`
	Effect        Effect           `json:"effect,omitempty"`
	Success       bool             `json:"success,omitempty"`
	HasArtifact   bool             `json:"has_artifact,omitempty"`
	Status        TerminalStatus   `json:"status,omitempty"`
	Revision      uint64           `json:"revision,omitempty"`
	EpisodeLevel  string           `json:"episode_level,omitempty"`
	EpisodeStatus CompactionStatus `json:"episode_status,omitempty"`
	TaskRef       string           `json:"task_ref,omitempty"`
	TaskStatus    TaskStatus       `json:"task_status,omitempty"`
}

type PortableQuery struct {
	Kind        RecordKind
	Effect      Effect
	HasArtifact *bool
	IDPrefix    string
	Cursor      int
	Limit       int
}

type scopedPosition struct {
	scope RecordScope
	index int
}

func (s RecordScope) valid() bool {
	return s.Valid()
}

// Valid reports whether all three scope identifiers are populated.
func (s RecordScope) Valid() bool {
	return s.SessionID != "" && s.TaskID != "" && s.AgentID != ""
}

func portable(r Record) PortableRecord {
	p := PortableRecord{ID: r.RecordID, Kind: r.Kind}
	if r.Outcome != nil {
		p.Effect = r.Outcome.Effect
		p.Success = r.Outcome.Success
		p.HasArtifact = r.Outcome.ArtifactID != ""
	}
	if r.Terminal != nil {
		p.Status = r.Terminal.Status
	}
	if r.ProjectionCommit != nil {
		p.Revision = r.ProjectionCommit.Revision
		p.HasArtifact = r.ProjectionCommit.ArtifactID != ""
	}
	if r.CompactionEpisode != nil {
		p.EpisodeLevel = r.CompactionEpisode.Level
		p.EpisodeStatus = r.CompactionEpisode.Status
	}
	if r.TaskUpdate != nil {
		p.TaskRef = r.TaskUpdate.Task.ID
		p.TaskStatus = r.TaskUpdate.Task.Status
		p.Revision = r.TaskUpdate.Task.Revision
	}
	return p
}

// Lookup returns only allowlisted metadata. Missing and out-of-scope IDs have the same result.
func (j *Journal) Lookup(scope RecordScope, id string) (PortableRecord, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.file == nil || j.blocked || !scope.valid() || len(id) > maxPortableID {
		return PortableRecord{}, false
	}
	position, ok := j.portablePositions[id]
	if !ok || position.scope != scope {
		return PortableRecord{}, false
	}
	return j.portableRecords[scope][position.index], true
}

// List returns a page and the next cursor scoped to this exact authorization context,
// bounded by both maxRecordPage (50) and maxPortablePageBytes (64 KiB).
func (j *Journal) List(scope RecordScope, cursor, limit int) ([]PortableRecord, int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	records := j.portableRecords[scope]
	if j.file == nil || j.blocked || !scope.valid() || cursor < 0 || cursor >= len(records) || limit <= 0 {
		return nil, 0
	}
	maxItems := min(limit, maxRecordPage, len(records)-cursor)
	page := make([]PortableRecord, 0, maxItems)
	totalBytes := 2 // "[]"
	i := cursor
	for ; i < cursor+maxItems; i++ {
		encoded, err := json.Marshal(records[i])
		if err != nil {
			break
		}
		needed := len(encoded)
		if len(page) > 0 {
			needed++ // ","
		}
		if totalBytes+needed > maxPortablePageBytes && len(page) > 0 {
			break
		}
		totalBytes += needed
		page = append(page, records[i])
	}
	if i >= len(records) {
		return page, 0
	}
	return page, i
}

// Search returns bounded allowlisted metadata hits (<= 50 hits, <= 64 KiB response)
// within the caller's authorized scope. Unauthorized or empty scopes never disclose existence.
func (j *Journal) Search(scope RecordScope, q PortableQuery) ([]PortableRecord, int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	records := j.portableRecords[scope]
	if j.file == nil || j.blocked || !scope.valid() || q.Cursor < 0 || q.Cursor >= len(records) || len(q.IDPrefix) > maxPortableID {
		return nil, 0
	}
	limit := q.Limit
	if limit <= 0 || limit > maxRecordPage {
		limit = maxRecordPage
	}
	var hits []PortableRecord
	totalBytes := 2
	for i := q.Cursor; i < len(records); i++ {
		rec := records[i]
		if q.Kind != "" && rec.Kind != q.Kind {
			continue
		}
		if q.Effect != "" && rec.Effect != q.Effect {
			continue
		}
		if q.HasArtifact != nil && rec.HasArtifact != *q.HasArtifact {
			continue
		}
		if q.IDPrefix != "" && !strings.HasPrefix(rec.ID, q.IDPrefix) {
			continue
		}
		encoded, err := json.Marshal(rec)
		if err != nil {
			continue
		}
		needed := len(encoded)
		if len(hits) > 0 {
			needed++
		}
		if len(hits) >= limit || (totalBytes+needed > maxPortablePageBytes && len(hits) > 0) {
			return hits, i
		}
		totalBytes += needed
		hits = append(hits, rec)
	}
	return hits, 0
}

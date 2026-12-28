package journal

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// HistoryProvenance identifies the exact historical record and explicitly marks
// that historical data is NOT current workspace code.
type HistoryProvenance struct {
	RecordID   string     `json:"record_id"`
	SessionID  string     `json:"session_id"`
	TaskID     string     `json:"task_id"`
	AgentID    string     `json:"agent_id"`
	Sequence   int64      `json:"sequence"`
	Kind       RecordKind `json:"kind"`
	Historical bool       `json:"historical"`
}

// HistoryEntry exposes strictly allowlisted portable historical metadata and
// bounded previews. Private reasoning, raw tool outputs, arguments, opaque
// provider state, and secrets are never included.
type HistoryEntry struct {
	Provenance    HistoryProvenance `json:"provenance"`
	Preview       string            `json:"preview"`
	Effect        Effect            `json:"effect,omitempty"`
	Success       bool              `json:"success,omitempty"`
	HasArtifact   bool              `json:"has_artifact,omitempty"`
	Status        TerminalStatus    `json:"status,omitempty"`
	Revision      uint64            `json:"revision,omitempty"`
	EpisodeLevel  string            `json:"episode_level,omitempty"`
	EpisodeStatus CompactionStatus  `json:"episode_status,omitempty"`
	TaskRef       string            `json:"task_ref,omitempty"`
	TaskStatus    TaskStatus        `json:"task_status,omitempty"`
}

type HistorySearchQuery struct {
	Literal     string
	ChildScopes []RecordScope
	Cursor      int
	Limit       int
}

const maxHistoryPreviewBytes = 256

func buildHistoryPreview(p PortableRecord, seq int64) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("[historical seq=%d kind=%s id=%s]", seq, p.Kind, p.ID))
	if p.Effect != "" {
		parts = append(parts, fmt.Sprintf("effect=%s success=%v", p.Effect, p.Success))
	}
	if p.HasArtifact {
		parts = append(parts, "artifact=present")
	}
	if p.Status != "" {
		parts = append(parts, "terminal="+string(p.Status))
	}
	if p.Revision > 0 {
		parts = append(parts, fmt.Sprintf("revision=%d", p.Revision))
	}
	if p.EpisodeLevel != "" || p.EpisodeStatus != "" {
		parts = append(parts, fmt.Sprintf("compaction=%s:%s", p.EpisodeLevel, p.EpisodeStatus))
	}
	if p.TaskRef != "" {
		parts = append(parts, fmt.Sprintf("task=%s status=%s", p.TaskRef, p.TaskStatus))
	}
	out := strings.Join(parts, " ")
	if len(out) > maxHistoryPreviewBytes {
		out = out[:maxHistoryPreviewBytes]
	}
	return out
}

func (j *Journal) collectAuthorizedEntriesLocked(scope RecordScope, childScopes []RecordScope) []HistoryEntry {
	allowed := make(map[RecordScope]bool, 1+len(childScopes))
	allowed[scope] = true
	for _, child := range childScopes {
		// Child scopes are only accepted if valid and explicitly within the same session.
		if child.Valid() && child.SessionID == scope.SessionID {
			allowed[child] = true
		}
	}
	var out []HistoryEntry
	for _, idx := range j.recordOrder {
		if !allowed[idx.scope] || idx.kind == KindLegacy {
			continue
		}
		pos, ok := j.portablePositions[idx.id]
		if !ok || pos.scope != idx.scope {
			continue
		}
		p := j.portableRecords[idx.scope][pos.index]
		out = append(out, HistoryEntry{
			Provenance: HistoryProvenance{
				RecordID:   idx.id,
				SessionID:  idx.scope.SessionID,
				TaskID:     idx.scope.TaskID,
				AgentID:    idx.scope.AgentID,
				Sequence:   idx.seq,
				Kind:       idx.kind,
				Historical: true,
			},
			Preview:       buildHistoryPreview(p, idx.seq),
			Effect:        p.Effect,
			Success:       p.Success,
			HasArtifact:   p.HasArtifact,
			Status:        p.Status,
			Revision:      p.Revision,
			EpisodeLevel:  p.EpisodeLevel,
			EpisodeStatus: p.EpisodeStatus,
			TaskRef:       p.TaskRef,
			TaskStatus:    p.TaskStatus,
		})
	}
	return out
}

// HistorySearch performs an authorized literal search over allowlisted portable
// historical entries (plus explicitly authorized same-session child scopes).
// Honors context cancellation and bounds hits to <= 50 and <= 64 KiB JSON.
func (j *Journal) HistorySearch(ctx context.Context, scope RecordScope, q HistorySearchQuery) ([]HistoryEntry, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if !scope.Valid() || q.Cursor < 0 || len(q.Literal) > maxHistoryPreviewBytes {
		return nil, 0, nil
	}
	j.mu.Lock()
	if j.file == nil || j.blocked {
		j.mu.Unlock()
		return nil, 0, nil
	}
	all := j.collectAuthorizedEntriesLocked(scope, q.ChildScopes)
	j.mu.Unlock()

	if q.Cursor >= len(all) {
		return nil, 0, nil
	}
	limit := q.Limit
	if limit <= 0 || limit > maxRecordPage {
		limit = maxRecordPage
	}
	var hits []HistoryEntry
	totalBytes := 2
	for i := q.Cursor; i < len(all); i++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		entry := all[i]
		if q.Literal != "" && !strings.Contains(entry.Preview, q.Literal) && !strings.Contains(entry.Provenance.RecordID, q.Literal) {
			continue
		}
		encoded, err := json.Marshal(entry)
		if err != nil {
			continue
		}
		needed := len(encoded)
		if len(hits) > 0 {
			needed++
		}
		if len(hits) >= limit || (totalBytes+needed > maxPortablePageBytes && len(hits) > 0) {
			return hits, i, nil
		}
		totalBytes += needed
		hits = append(hits, entry)
	}
	return hits, 0, nil
}

// HistoryRead returns paginated historical entries with provenance and bounded
// previews, honoring cancellation and 50-item / 64 KiB JSON limits.
func (j *Journal) HistoryRead(ctx context.Context, scope RecordScope, childScopes []RecordScope, cursor, limit int) ([]HistoryEntry, int, error) {
	return j.HistorySearch(ctx, scope, HistorySearchQuery{
		ChildScopes: childScopes,
		Cursor:      cursor,
		Limit:       limit,
	})
}

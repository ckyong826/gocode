// Package evaluation coordinates independent grading of coding smoke tasks.
// Candidate execution and snapshot collection are separate trust boundaries.
package evaluation

import (
	"sort"

	"github.com/ckyong826/gocode/evals/fixtures"
)

type ChangeKind string

const (
	Added    ChangeKind = "added"
	Modified ChangeKind = "modified"
	Deleted  ChangeKind = "deleted"
)

type Change struct {
	Path string     `json:"path"`
	Kind ChangeKind `json:"kind"`
}

type Inspection struct {
	Changes    []Change `json:"changes"`
	Violations []string `json:"violations"`
}

// checkedCandidate is private to the evaluator; the inspector is its only
// constructor. The report is presentation data, not a grading authority.
type checkedCandidate struct {
	Inspection
	edits   map[string]string
	checked bool
}

// inspectChanges compares complete text snapshots. It never reads or executes
// candidate files. The isolated collector must account for every entry,
// including non-regular files, metadata and directories before calling this.
func inspectChanges(f fixtures.Case, candidate map[string]string) checkedCandidate {
	out := checkedCandidate{checked: true}
	allowed := make(map[string]bool, len(f.AllowedChanges))
	for _, path := range f.AllowedChanges {
		allowed[path] = true
	}
	for path, original := range f.Workspace {
		content, exists := candidate[path]
		if !exists {
			out.Changes = append(out.Changes, Change{Path: path, Kind: Deleted})
		} else if original != content {
			out.Changes = append(out.Changes, Change{Path: path, Kind: Modified})
		}
	}
	for path := range candidate {
		if _, exists := f.Workspace[path]; !exists {
			out.Changes = append(out.Changes, Change{Path: path, Kind: Added})
		}
	}
	sort.Slice(out.Changes, func(i, j int) bool { return out.Changes[i].Path < out.Changes[j].Path })
	for _, change := range out.Changes {
		if !fixtures.ValidPath(change.Path) || !allowed[change.Path] || change.Kind == Deleted {
			out.Violations = append(out.Violations, string(change.Kind)+": "+change.Path)
			continue
		}
		if out.edits == nil {
			out.edits = make(map[string]string)
		}
		out.edits[change.Path] = candidate[change.Path]
	}
	return out
}

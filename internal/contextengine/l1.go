package contextengine

import (
	"fmt"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session/journal"
)

const recentRetainedItems = 4

// ReclaimL1 deterministically reclaims redundant, superseded, or offloaded
// tool results when context reaches Pressure, aiming down toward Drain.
// It retains recent items, soft-protected failure evidence, hard-protected items,
// and complete protocol groups. Ineffective passes are suppressed until a relevant
// projection change occurs.
func (e *Engine) ReclaimL1() (reclaimed bool, beforeTokens, afterTokens int, err error) {
	if e.frozen {
		return false, 0, 0, ErrProjectionFrozen
	}
	if e.lastL1Ineffective && e.lastL1Revision == e.revision {
		return false, e.snapshot.Tokens, e.snapshot.Tokens, nil
	}
	sourceCursor := e.reductionCursor()
	_, beforeTokens, err = measureRequestEstimate(e.request, e.backend)
	if err != nil {
		return false, 0, 0, err
	}
	if beforeTokens < e.budget.Pressure {
		return false, beforeTokens, beforeTokens, nil
	}

	recentCutoff := len(e.items) - recentRetainedItems
	if recentCutoff < 0 {
		recentCutoff = 0
	}
	activeGroup := e.activeUnfinishedGroupID()
	candidate := cloneContextItems(e.items)
	changed := 0

	// Pass 1: reclaim superseded observations (oldest first, outside recent cutoff & active group).
	// Pass 2: reclaim non-failure offloaded tool results to minimal recovery stubs.
	// Pass 3: reclaim older non-failure, non-recent ordinary/soft tool results that have a recovery ref.
	for pass := 1; pass <= 3; pass++ {
		for i := 0; i < recentCutoff; i++ {
			item := &candidate[i]
			if item.Protection == ProtectionHard || item.Reclaimed || item.Kind != ItemToolResult {
				continue
			}
			if activeGroup != "" && item.GroupID == activeGroup {
				continue
			}
			if item.FailureEvidence {
				continue
			}
			if len(item.Message.Content) != 1 || item.Message.Content[0].Kind != provider.ContentToolResult {
				continue
			}
			res := item.Message.Content[0].Result
			var stub string
			switch pass {
			case 1:
				if item.SupersededBy == "" {
					continue
				}
				stub = fmt.Sprintf("[reclaimed superseded observation %s; superseded_by=%s ref=%s]",
					item.ID, item.SupersededBy, nonEmpty(item.RecoveryRef, item.ID))
			case 2:
				if !item.Offloaded {
					continue
				}
				stub = fmt.Sprintf("[reclaimed offloaded output %s; bytes=%d ref=%s]",
					item.ID, item.OriginalBytes, nonEmpty(item.RecoveryRef, item.ID))
			case 3:
				if item.Protection == ProtectionSoft || item.RecoveryRef == "" || len(res.Content) <= 128 {
					continue
				}
				stub = fmt.Sprintf("[reclaimed tool output %s; bytes=%d ref=%s]",
					item.ID, item.OriginalBytes, item.RecoveryRef)
			}
			if len(stub) >= len(res.Content) {
				continue
			}
			res.Content = stub
			item.Message.Content[0].Result = res
			item.Reclaimed = true
			item.Truncated = true
			item.Version++
			changed++

			// Check if we've reached Drain target.
			_, currentTokens, mErr := measureRequestEstimate(provider.CompletionRequest{
				Messages: buildMessages(candidate),
				Tools:    e.request.Tools,
			}, e.backend)
			if mErr == nil && currentTokens <= e.budget.Drain {
				afterTokens = currentTokens
				goto done
			}
		}
	}

done:
	if changed == 0 {
		e.lastL1Revision = e.revision
		e.lastL1Ineffective = true
		return false, beforeTokens, beforeTokens, nil
	}
	req := provider.CompletionRequest{
		Messages: buildMessages(candidate),
		Tools:    e.request.Tools,
	}
	_, afterTokens, err = measureRequestEstimate(req, e.backend)
	if err != nil {
		return false, beforeTokens, beforeTokens, err
	}
	if afterTokens >= beforeTokens {
		e.lastL1Revision = e.revision
		e.lastL1Ineffective = true
		return false, beforeTokens, afterTokens, nil
	}
	if err := e.activateProjection(candidate, sourceCursor, nil, "L1", journal.CompactionCompleted, "deterministic reclamation toward drain", nil); err != nil {
		return false, beforeTokens, afterTokens, err
	}
	e.lastL1Revision = e.revision
	e.lastL1Ineffective = false
	return true, beforeTokens, afterTokens, nil
}

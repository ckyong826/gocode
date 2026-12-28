package contextengine

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
)

// ToolResultMeta carries trusted execution metadata for L0 ingress hygiene.
type ToolResultMeta struct {
	ToolName      string
	ArgumentsJSON string
	SideEffecting bool
	RecordID      string
	ArtifactID    string
	ArtifactBytes int64
	SourceSeq     int64
}

// readIdentity extracts a canonical path+range content key for trusted read-only
// file observations so unchanged rereads can be deduplicated and changed rereads
// supersede older versions without rewriting history.
func readIdentity(toolName, argsJSON string) string {
	if toolName != "read" || strings.TrimSpace(argsJSON) == "" {
		return ""
	}
	var args struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil || strings.TrimSpace(args.Path) == "" {
		return ""
	}
	return fmt.Sprintf("read:%s:%d:%d", args.Path, args.StartLine, args.EndLine)
}

func boundedPreview(content string, previewBytes int) string {
	if previewBytes <= 0 {
		previewBytes = DefaultOffloadPreviewBytes
	}
	if len(content) <= previewBytes {
		return content
	}
	headLen := previewBytes / 2
	tailLen := previewBytes - headLen
	// Avoid splitting multi-byte UTF-8 runes at slice boundaries.
	head := trimUTF8Prefix(content, headLen)
	tail := trimUTF8Suffix(content, tailLen)
	return head + "\n... [truncated] ...\n" + tail
}

func trimUTF8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && (s[i]&0xc0) == 0x80 {
		i--
	}
	return s[:i]
}

func trimUTF8Suffix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := len(s) - maxBytes
	for i < len(s) && (s[i]&0xc0) == 0x80 {
		i++
	}
	return s[i:]
}

// applyL0 performs L0 ingress hygiene on an incoming tool result:
//   - deduplicates unchanged trusted path/range observations,
//   - supersedes older versions of the same path/range without rewriting history,
//   - offloads oversized captured data to a durable private artifact with bounded
//     preview, size, status, recovery ref, and explicit truncation disclosure.
func (e *Engine) applyL0(r provider.ToolResult, meta ToolResultMeta) (ContextItem, error) {
	itemID := fmt.Sprintf("item-%d", e.nextItemSeq())
	originalBytes := int64(len(r.Content))
	digest := contentDigest(r.Content)
	contentKey := ""
	if !r.IsError && !meta.SideEffecting {
		contentKey = readIdentity(meta.ToolName, meta.ArgumentsJSON)
	}
	recoveryRef := meta.RecordID
	artifactID := meta.ArtifactID
	artifactBytes := meta.ArtifactBytes
	if recoveryRef == "" {
		recoveryRef = itemID
	}

	display := r
	offloaded := false
	truncated := false
	status := "ok"
	if r.IsError {
		status = "error"
	}

	// 1. Check existing active items with the same trusted contentKey.
	if contentKey != "" {
		matchedSame := false
		for i := len(e.items) - 1; i >= 0; i-- {
			prev := &e.items[i]
			if prev.ContentKey != contentKey || prev.SupersededBy != "" {
				continue
			}
			if prev.ContentDigest == digest && !matchedSame {
				// Unchanged content: keep previous item intact and emit a compact
				// deduplicated reference while still allowing future fresh rereads.
				prevRef := prev.RecoveryRef
				if prevRef == "" {
					prevRef = prev.ID
				}
				display.Content = fmt.Sprintf("[unchanged observation %s (%d bytes, status=%s); identical to %s, ref=%s]",
					contentKey, originalBytes, status, prev.ID, prevRef)
				truncated = len(display.Content) < len(r.Content)
				matchedSame = true
				break
			}
			if prev.ContentDigest != digest {
				// Content changed (fresh reread): supersede all prior active versions without rewriting history.
				prev.SupersededBy = itemID
			}
		}
	}

	// 2. Offload oversized captured payloads to a durable private artifact before
	// replacing projection content with a bounded preview and truncation disclosure.
	threshold := e.offloadThreshold
	if threshold <= 0 {
		threshold = DefaultOffloadThreshold
	}
	if len(display.Content) > threshold {
		if artifactID == "" && e.agentJournal != nil && !e.agentJournal.IsBlocked() {
			id, size, err := e.agentJournal.StoreArtifact([]byte(r.Content))
			if err != nil {
				return ContextItem{}, fmt.Errorf("offload tool result artifact: %w", err)
			}
			artifactID, artifactBytes = id, size
		}
		if artifactID != "" {
			recoveryRef = artifactID
		}
		preview := boundedPreview(r.Content, e.offloadPreviewBytes)
		display.Content = fmt.Sprintf(
			"[offloaded tool output: tool=%s status=%s bytes=%d truncated=true ref=%s]\n%s\n[end preview; do not rerun effectful tools to recover output]",
			nonEmpty(meta.ToolName, "tool"), status, originalBytes, recoveryRef, preview,
		)
		offloaded = true
		truncated = true
	}

	protection := ProtectionOrdinary
	if r.IsError || (!meta.SideEffecting && contentKey != "") {
		// Failure evidence and active read observations are soft-protected hints.
		protection = ProtectionSoft
	}

	item := ContextItem{
		ID:              itemID,
		Origin:          protocol.OriginTool,
		Scope:           e.scopeString(),
		RecoveryRef:     recoveryRef,
		ArtifactID:      artifactID,
		ArtifactBytes:   artifactBytes,
		Version:         1,
		Protection:      protection,
		Kind:            ItemToolResult,
		Message:         provider.Message{Role: provider.RoleTool, Content: []provider.ContentBlock{{Kind: provider.ContentToolResult, Result: display}}},
		ContentKey:      contentKey,
		ContentDigest:   digest,
		Offloaded:       offloaded,
		OriginalBytes:   originalBytes,
		Truncated:       truncated,
		FailureEvidence: r.IsError,
		GroupID:         e.currentGroupID,
		SourceSeq:       meta.SourceSeq,
		ToolName:        meta.ToolName,
		SideEffecting:   meta.SideEffecting,
	}
	return item, nil
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// Package journal implements the Phase 2A.2 M4a durable execution foundation:
// versioned private JSONL v2 logs, artifact quotas and pinning, v1-to-v2
// migration, portable authorized lookup, and the root capacity ledger.
package journal

import "errors"

// FormatVersion is the only v2 journal schema version accepted by this build.
// Unknown versions fail closed.
const FormatVersion = 2

// Phase 2A.2 §14.1 initial safety limits.
const (
	DefaultSegmentBytes        int64 = 32 << 20  // 32 MiB log segments
	DefaultRootStorageBytes    int64 = 512 << 20 // 512 MiB root storage
	DefaultAgentLogBytes       int64 = 128 << 20 // 128 MiB agent log
	DefaultMaxArtifactBytes    int64 = 16 << 20  // 16 MiB per artifact
	DefaultArtifactQuotaBytes  int64 = 256 << 20 // 256 MiB aggregate artifact quota
	DefaultMaxEventBytes       int64 = 8 << 20   // 8 MiB single event
	DefaultPageBytes           int   = 64 << 10  // 64 KiB pagination response
	DefaultMaxSearchHits       int   = 50        // 50 search hits per 64 KiB response
	DefaultCleanupReserveBytes int64 = 1 << 20   // 1 MiB cleanup reserve per writer
	DefaultAgentBufferBytes    int64 = 64 << 20  // 64 MiB managed buffers per agent
	DefaultRootBufferBytes     int64 = 192 << 20 // 192 MiB managed buffers per root

	DefaultMaxSummaryTokens      = 4096
	DefaultMaxVerificationTokens = 1024
	DefaultMaxHandoverTokens     = 1024
	DefaultMaxTransientRetries   = 2
)

// Limits holds validated storage, pagination, and reduction bounds.
type Limits struct {
	SegmentBytes        int64
	RootStorageBytes    int64
	AgentLogBytes       int64
	MaxArtifactBytes    int64
	ArtifactQuotaBytes  int64
	MaxEventBytes       int64
	PageBytes           int
	MaxSearchHits       int
	CleanupReserveBytes int64
	AgentBufferBytes    int64
	RootBufferBytes     int64
	MaxSummaryTokens    int
	MaxVerifyTokens     int
	MaxHandoverTokens   int
	MaxTransientRetries int
}

// DefaultLimits returns the Phase 2A.2 §14.1 initial safety limits.
func DefaultLimits() Limits {
	return Limits{
		SegmentBytes:        DefaultSegmentBytes,
		RootStorageBytes:    DefaultRootStorageBytes,
		AgentLogBytes:       DefaultAgentLogBytes,
		MaxArtifactBytes:    DefaultMaxArtifactBytes,
		ArtifactQuotaBytes:  DefaultArtifactQuotaBytes,
		MaxEventBytes:       DefaultMaxEventBytes,
		PageBytes:           DefaultPageBytes,
		MaxSearchHits:       DefaultMaxSearchHits,
		CleanupReserveBytes: DefaultCleanupReserveBytes,
		AgentBufferBytes:    DefaultAgentBufferBytes,
		RootBufferBytes:     DefaultRootBufferBytes,
		MaxSummaryTokens:    DefaultMaxSummaryTokens,
		MaxVerifyTokens:     DefaultMaxVerificationTokens,
		MaxHandoverTokens:   DefaultMaxHandoverTokens,
		MaxTransientRetries: DefaultMaxTransientRetries,
	}
}

// Validate rejects non-positive or inconsistent storage and budget bounds.
func (l Limits) Validate() error {
	if l.SegmentBytes <= 0 || l.RootStorageBytes <= 0 || l.AgentLogBytes <= 0 ||
		l.MaxArtifactBytes <= 0 || l.ArtifactQuotaBytes <= 0 || l.MaxEventBytes <= 0 ||
		l.PageBytes <= 0 || l.MaxSearchHits <= 0 || l.CleanupReserveBytes <= 0 ||
		l.AgentBufferBytes <= 0 || l.RootBufferBytes <= 0 {
		return errors.New("journal limits must be positive")
	}
	if l.MaxEventBytes > l.SegmentBytes {
		return errors.New("max event bytes exceeds segment size")
	}
	if l.AgentLogBytes > l.RootStorageBytes {
		return errors.New("agent log limit exceeds root storage")
	}
	if l.MaxArtifactBytes > l.ArtifactQuotaBytes {
		return errors.New("max artifact bytes exceeds artifact quota")
	}
	if l.ArtifactQuotaBytes > l.RootStorageBytes {
		return errors.New("artifact quota exceeds root storage")
	}
	if l.CleanupReserveBytes >= l.ArtifactQuotaBytes {
		return errors.New("cleanup reserve must leave usable artifact quota")
	}
	if l.AgentBufferBytes > l.RootBufferBytes {
		return errors.New("agent buffer limit exceeds root buffer limit")
	}
	if l.MaxSummaryTokens <= 0 || l.MaxSummaryTokens > DefaultMaxSummaryTokens ||
		l.MaxVerifyTokens <= 0 || l.MaxVerifyTokens > DefaultMaxVerificationTokens ||
		l.MaxHandoverTokens <= 0 || l.MaxHandoverTokens > DefaultMaxHandoverTokens ||
		l.MaxTransientRetries < 0 || l.MaxTransientRetries > DefaultMaxTransientRetries {
		return errors.New("invalid reduction token or retry bounds")
	}
	return nil
}

# Phase 2A.2 — Durable Context Reduction (WIP)

Tracking issue: #28 (`phase-2a/durable-context-reduction`, based on merged Phase 2A.1 `8f67b0e`).

## Milestone Sequencing

M4a prerequisites are implemented and verified first before enabling M3 active projection reduction (L0–L4). Existing Phase 1 and Phase 2A.1 workflows remain active and untouched until each M4a and M3 gate passes.

### M4a — Durable Execution Prerequisites (in progress)
- [x] `internal/session/journal`: versioned private JSONL v2 log per agent, monotonic sequence, stable session/task/agent/operation/record IDs, in-memory ID/offset index rebuilt on open, torn-tail recovery, unknown-version fail-closed.
- [x] `internal/session/journal`: §14.1 initial safety limits (`32 MiB` segments, `512 MiB` root storage, `128 MiB` agent log, `16 MiB` per artifact, `256 MiB` artifact quota, `8 MiB` event, `64 KiB` pages, `1 MiB` cleanup reserve, bounded summary/verify/handover token caps).
- [x] `internal/session/journal`: serialized acceptance and operation intent/start/outcome lifecycle with stale generation/guidance rejection and post-start persistence failure -> `ErrUncertainState`.
- [x] `internal/session/journal`: direct authorized lookup, bounded pagination, and portable-field allowlist excluding private reasoning and authorization internals; unauthorized lookups return uniform `ErrNotFound`.
- [x] `internal/session/journal`: artifact storage with quota + cleanup reserve, pinning, and explicit expiration.
- [x] `internal/session/journal`: verbatim protection of accepted unresolved user inputs.
- [x] `internal/session/journal`: idempotent v1-to-v2 migration under owner-aware locking with deterministic IDs, atomic mapping publication, legacy interruption marked uncertain, and original v1 file preserved untouched.
- [x] `internal/session/journal`: restart-safe root capacity ledger with conservative reservation, category bounds, and unknown-usage retention.
- [ ] Wire `internal/session/journal` into `internal/agent`, `internal/tool`, and `internal/client` execution boundaries (including segment rotation and read-only classification).

### M3 — Active Projection and L0–L4 Recovery (next)
- [ ] Context item model (stable ID, origin, scope, recovery ref, version, hard/soft protection) and atomic projection commits with cursor-based replay.
- [ ] L0 deduplication/supersede/offloading with bounded previews and truncation disclosure.
- [ ] L1 deterministic reclamation toward drain.
- [ ] L2 exclusive compaction scheduler, native/anchored generic fallback, structural validation, and max 3 semantic generations per episode.
- [ ] L3 deterministic portable reconstruction and L4 recoverable stop + optional handover.
- [ ] Direct mandatory floor `F` and headroom `H = ceil(5% B)` enforcement, `/compact [focus]`, and `/context` diagnostics.

## Compatibility and Rollback

Legacy v1 session logs in `sessions/<id>.jsonl` are never modified in place by v2 migration. Rolling back to Phase 2A.1 leaves all existing v1 sessions readable and usable. Full task continuation and task-aware release remain disabled until Phase 2A.3.

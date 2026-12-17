# Phase 2A.2 — Durable Context Reduction

Tracking issue: #28 (`phase-2a/durable-context-reduction`, based on merged Phase 2A.1 `8f67b0e`).

## Architecture and Milestone Coverage

### M4a — Durable Execution Prerequisites (`internal/session/journal`)
- Versioned private JSONL v2 log per agent (`FormatVersion = 2`, unknown versions fail closed), monotonic sequence, stable `session`/`task`/`agent`/`operation`/`record` IDs, and in-memory ID/offset index rebuilt on open.
- §14.1 initial safety limits (`32 MiB` log segments, `512 MiB` root storage, `128 MiB` agent log, `16 MiB`/artifact, `256 MiB` aggregate artifact quota, `8 MiB` event, `64 KiB` pages, `50` search hits, `1 MiB` cleanup reserve, `64 MiB`/`192 MiB` managed buffers, `4096` summary / `1024` verification / `1024` handover token caps, max `2` transient retries).
- Owner-aware exclusive locking, torn-tail truncation with explicit `KindRecovery`, mid-file corruption fail-closed, serialized acceptance & `Intent → Start → Outcome` lifecycle with stale generation/guidance rejection, and post-start persistence failure → `ErrUncertainState`.
- Direct indexed lookup, bounded pagination (`64 KiB`), and bounded search (`50` hits / `64 KiB`) over a strict portable-field allowlist excluding `ContentReasoning` and internal authorization state; unauthorized scopes return uniform `ErrNotFound`.
- Artifact storage with quota + cleanup reserve, live/uncertain pinning, and explicit expiration (`ErrArtifactExpired`).
- Immediate verbatim protection of accepted unresolved user prompts.
- Idempotent `MigrateV1ToV2` under owner-aware v1 locking with deterministic IDs, reopen/validate before atomic `.v2map` publication, legacy interrupted turns marked uncertain, and original v1 file untouched.
- Restart-safe `RootLedger` with atomic conservative reservation, per-category count bounds, reliable usage reconciliation, and retention of unknown charges.

### M3 — Active Projection and L0–L4 Reduction (`internal/contextengine`)
- `Projection`: stable context item IDs, origin, scope, durable recovery refs, hard/soft protection, atomic `Commit` (validating competing base, hard protection, and recovery ref durability before durable sync; freezes on uncertain sync), and `ReplayAfterCursor` deduplicating by stable ID without historical execution.
- `Reducer`:
  - **L0**: content/path/range deduplication (with fresh reread support), superseding without rewriting history, oversized capture offloading to durable artifacts with bounded previews and explicit truncation disclosure.
  - **L1**: deterministic reclamation of superseded/offloaded items toward `Drain` while retaining recent items, hard/soft-protected items, failure evidence, and complete protocol groups, suppressing ineffective passes until projection changes.
  - **L2**: exclusive compaction scheduler rejecting mixed compaction/tool batches with one correlated outcome each, coalescing pending schedule IDs, native compaction only when `Capabilities.CanCompact` is true on the actual adapter, anchored generic fallback stripping `ContentReasoning` and preserving verbatim user text, max `3` semantic generations + `1` optional verification, structural validation gates, and 2-cycle no-progress escalation persisted across restarts/provider switches.
  - **L3**: deterministic portable reconstruction in strict priority order (mandatory policy/hard-protected text → task status/unknown effects → fresh observations → failure evidence → summaries/refs).
  - **L4**: deterministic `RecoverableStop` with task status, unknown effects, failed checks, evidence IDs, pending instructions, resume options, and bounded optional handover (`<= 1024` tokens).
  - **Floor & Headroom**: direct mandatory floor `F` measurement and `H = ceil(5% B)` enforcement allowing one warned ordinary inference when `F >= Critical` and `F+H <= B`, or escalating to L3/L4 without unchanged overflow resends.
  - **Diagnostics**: `Diagnostics()` and `FormatContextDiagnostics()` ready for `/context` and `/compact [focus]` presentation.

## Compatibility, Rollback, and Residual Scope

- Legacy v1 sessions in `sessions/<id>.jsonl` are never modified in place and remain readable and usable on downgrade to Phase 2A.1.
- No new database, configurable hook framework, or dynamic plugin loader is introduced.
- Full task continuation and task-aware protection release remain disabled until Phase 2A.3.
- Runtime wiring of `internal/session/journal` + `contextengine.Reducer` into `internal/agent/loop.go` and TUI `/compact` + `/context` slash command dispatch in `internal/client` remain isolated follow-up integration steps once these foundation gates are verified green on Linux and Windows CI.

# Phase 2A.2 — Durable execution and context reduction (M4a + M3)

## Summary

Phase 2A.2 enables durable execution (M4a) and active context projection with L0–L4 reduction (M3) backed by the v2 private JSONL journal. Compaction and reduction only activate when backed by durable v2 references, hard protection for accepted original user text, and uncertain-effect handling.

### M4a — Durable execution

- **Versioned private JSONL per agent**: Monotonic sequences, stable session/task/agent/operation/record IDs, in-memory ID/offset index rebuilt on open, 32 MiB log segment rotation, 128 MiB per-agent log cap, 512 MiB root storage cap, 8 MiB record cap, and 1 MiB cleanup reserve per writer.
- **Accepted input, responses, operations, recovery, terminal**: Persists accepted input verbatim, completed responses (without private reasoning), operation intent/start/outcome (with short ordering lock serializing acceptance and starts, rechecking cancellation/guidance/preconditions before start, and waiting for approval/executing outside locks), recovery repair intents, and terminal events. Read-only local reads and denied operations persist `tool_result` without a durable start.
- **Artifacts, pinning, and retirement**: Private content-addressed artifacts up to 16 MiB per artifact and 256 MiB aggregate quota are written and synced before publishing outcomes or projection commits. Dependencies reachable from live outcomes, active projection commits, pending inputs, and uncertain operations remain pinned. `RetireArtifacts` explicitly records `artifact_expire` and removes unpinned retired artifacts only when there are no uncertain operations; authorized reads of expired artifacts return `ErrArtifactExpired`, while unauthorized scopes receive `errRecordNotFound` without disclosing existence.
- **Portable lookup and search**: `Lookup`, `List`, and `Search` enforce strict `RecordScope` authorization, allowlisted portable fields (excluding prompts, focus text, raw tool output, arguments, reasoning, and secrets), and 50-item / 64 KiB response caps.
- **Managed buffers**: `MemoryPool` enforces 64 MiB/agent and 192 MiB/root buffer limits.
- **Root token budget ledger**: Atomically reserves conservative capacity before dispatch across `ordinary`, `native`, `summary`, `verification`, `retry`, and `handover` categories with separate bounded call limits. Reconciles reliable usage, retains unknown charges across restarts, and disables uncharged remote token counting while active.

### M3 — Active projection and L0–L4 reduction

- **Projection items and atomic commits**: Tracks stable item ID, origin, scope, recovery ref, artifact ref, version, and protection (`hard`, `soft`, `ordinary`). All accepted unresolved original user text is `hard`-protected verbatim immediately and never released prior to Phase 2A.3. `AppendProjectionCommit` durably writes the reconstructible snapshot artifact before publishing `KindProjectionCommit` with competing `BaseRevision` validation; uncertain sync freezes the handle (`ErrProjectionFrozen`) until reopen.
- **Source-cursor replay**: `ReplayFromJournal` loads the latest committed snapshot and replays applicable records strictly after `commit.SourceCursor` (not physical commit offset), preserving concurrent accepted inputs once, deduplicating stable IDs, refreshing instructions, and never executing historical tools.
- **L0 ingress hygiene**: Deduplicates unchanged trusted `read` path/range observations, supersedes changed rereads without rewriting history, and offloads oversized captured tool output to private artifacts with bounded preview, size, status, recovery ref, and explicit truncation disclosure.
- **L1 deterministic reclamation**: Reclaims superseded/offloaded non-failure results from `Pressure` toward `Drain`, preserving recent items, soft-protected failure evidence, hard-protected items, and complete protocol groups. Suppresses ineffective passes until a relevant change occurs.
- **L2 exclusive compaction**: Exclusive scheduler for `manual` (`/compact [focus]`), `model` (exclusive `compact` tool call), and `mandatory` requests. Mixed compaction + tool batches are rejected with one correlated error outcome per call; valid exclusive calls record a durable scheduled receipt, close the group, and compact at the boundary. Pending schedules coalesce preserving all IDs and resume across restart. Uses `NativeCompactor` only when `Capabilities.CanCompact` is true and implemented; otherwise uses tool-disabled anchored iterative generic fallback with chronological complete groups, preflight chunking, stripped private reasoning, separate verbatim user text, and candidate rejection for empty/malformed/truncated responses. Structural validation gates (budget+headroom, protocol, hard protection, authorized refs, durability) run before optional semantic verification (`<= 1024` output, max 1); verification cannot override structural gates. Caps: `<= 4096` summary output, `<= 1024` verification/handover output (clamped to provider/root limits), max 3 semantic generations/episode, max 2 transient retries.
- **L3 deterministic portable reconstruction**: Reconstructs without model calls or tool execution in exact priority order: (1) mandatory policy + verbatim protected user text + active protocol obligations, (2) task status/unknowns, (3) fresh authorized observations, (4) recent complete groups/failure evidence, (5) earlier summaries/recovery refs.
- **L4 recoverable stop & floor/headroom admission**: Measures mandatory floor `F` directly with `H = ceil(5% * B)`. When `F >= Critical` and `F + H <= B`, allows one ordinary inference at a time with `U + H <= B` and emits a warning. Never resends an unchanged overflowing request. Anti-thrash persists `NoProgressCycles` and `L3Exhausted` across restart and provider switch; after two no-progress cycles it bounds excerpts, warns, escalates to L3, and stops with a deterministic L4 report (task status, unknown effects, failed checks, authorized evidence IDs, pending instructions, resume options, and optional single bounded handover). Context reduction never performs external undo and exposes no user rollback command.
- **CLI / TUI commands**: `/compact [focus]` runs manual durable compaction; `/context` reports budget thresholds, floor `F`, reserve/headroom `H`, projection revision/cursor, pinned artifacts, and reduction counts (`scheduled`, `completed`, `no_benefit`, `failed`, `cancelled`) plus last episode reason.

## Compatibility, downgrade, and deferred scope

- **Legacy v1 preservation & downgrade**: V1 session migration verifies the v1 source under owner-aware locking, publishes a separate v2 snapshot and `.v2map`, and leaves the v1 `.jsonl` untouched. Keep the original v1 file to downgrade to older builds (older builds ignore v2 journals and lack v2 execution/compaction evidence; inspect workspace effects before falling back after any interruption).
- **Empty lock files**: Empty v2 lock files remain on disk and release at close/process exit. Legacy empty lock files written by older builds require manual verification.
- **Deferred to Phase 2A.3**: Full task continuation, task-aware protection release, and cross-provider opaque continuation migration remain disabled (`ErrUnsupportedMigration` rejects incompatible cross-provider opaque migration safely).

## Verification record

- **Base commit**: `0c30cbaaf1fceb6c7672b117ed1d9ca3f313189a` (plus Phase 2A.2 changes on branch `practice/issue-28`)
- **Environment**: `go1.27.4 windows/amd64`, `Microsoft Windows NT 10.0.26300.0`, CPU `Intel(R) Core(TM) Ultra 7 165H`
- **Provider profile & permissions**: Offline deterministic scripted providers, fake/fault-injectable journal append hooks, read-only & full-access native tool workspaces. No paid live API calls.
- **Automated checks run**:
  - `go vet ./...`: PASS
  - `go test ./...`: PASS (all packages, including architecture boundaries, M4a fault/retirement/memory/portable tests, M3 `R01`–`R18` tests, agent overflow/mixed-batch/exclusive-compact tests, and client `/compact` + `/context` tests)
  - `BenchmarkPhase2A2` (`-benchtime=5x -count=3`, 3 repetitions × 5 ops, 0 failures/timeouts):
    - `B03_L0OffloadAndDedup`: median `5.22 ms/op`, tail `6.12 ms/op` (~41.6 KiB/op, 126 allocs/op)
    - `B04_L1Reclaim`: median `7.89 ms/op`, tail `7.96 ms/op` (~84.7 KiB/op, 434 allocs/op)
    - `B05_L2Compact`: median `24.04 ms/op`, tail `25.40 ms/op` (~98.0 KiB/op, 497 allocs/op)
    - `B06_L3Reconstruct`: median `24.48 ms/op`, tail `25.74 ms/op` (~74.2 KiB/op, 405 allocs/op)
    - `B07_L4RecoverableStop`: median `1.87 ms/op`, tail `1.97 ms/op` (~38.3 KiB/op, 166 allocs/op)
    - `B12_ReplayFromSourceCursor`: median `3.74 ms/op`, tail `3.94 ms/op` (~68.9 KiB/op, 544 allocs/op)
- **Unverified platforms / providers (required before final release sign-off)**:
  - Linux regression suite and Linux `-race` CI run (verified locally on Windows; Linux CI verification must run in GitHub Actions).
  - Live paid provider endpoints (not exercised by offline deterministic verification).

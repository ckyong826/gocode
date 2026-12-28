# Phase 2A.3 — Task continuity, explicit resume, and portable model switching (M4b)

## Summary

Phase 2A.3 (Issue #29, Milestone M4b) adds persistent task state, task-aware protection release, explicit resume with operation reconciliation, authorized historical search/read, and portable provider/model migration on top of the Phase 2A.2 durable journal and context engine.

### Persistent task state

- **Simple todo → persistent promotion (no downgrade)** ([task.go](file:///D:/Freelances/gocode/internal/contextengine/task.go)): `TaskService` tracks lightweight in-memory simple todos (`TaskModeSimple`) and promotes them via `ShouldPromote` / `Promote` when tracked work items or acceptance criteria span multiple steps, cross-run verification is needed, or the user/model requests promotion. Once promoted to `TaskModePersistent`, downgrading is rejected with `ErrCannotDowngradeTask` so verification gates cannot be bypassed.
- **Authoritative `task_updated` stream + replaceable snapshot** ([journal/task.go](file:///D:/Freelances/gocode/internal/session/journal/task.go)): The owning parent's `KindTaskUpdated` journal stream is authoritative, enforcing `ExpectedRevision` (`ErrTaskRevisionConflict`), idempotent `UpdateID` (`ErrTaskUpdateConflict` on mismatch), and single-writer ownership (`ErrTaskOwnerMismatch`). Cross-session handover transfers single-writer ownership via `HandoverFrom` without allowing a second concurrent writer. The optional `.tasks.snapshot.json` cache is verified against the stream sequence and digest and rebuilt automatically whenever missing, stale, corrupt, or ahead of the authoritative stream.
- **Original input protection, late clarifications, archive/reopen, and controlled release**: Accepted inputs are persisted and protected before task association. Pausing, archiving, or reassigning preserves all `OriginalMsgRefs` and `UnresolvedInputIDs`. `LinkClarification` attaches late user clarifications, increments `InputRevision`, and invalidates stale verification reviews (`Status = "stale"`). `Reopen` restores every verbatim original user message from the journal or stops with `ErrReopenReconciliationRequired` if any original input is missing/unreadable. `ReleaseTaskProtection` releases `ProtectionHard` in the active projection only upon verified completion or explicit user closure/supersession when no other non-closed task references the input, while preserving all original durable records in the journal.
- **Complex completion deterministic gate & atomic completion vs. acceptance**: `Complete` runs under `WithOrderLock` to check `LatestAcceptedInputSequence` against `ObservedInputSeq` (`ErrStaleCompletionReplan` if a newer accepted input arrived) and accounts for cancellation/undrained inputs (`ErrUndrainedInputs`). Complex completion requires model review, matching `TaskRevision` / `InputRevision` / `Generation`, zero unresolved conflicts, all work items `"done"`, zero uncertain operations, and authorized evidence references—returning `IncompleteCompletionError` rather than unverified success.

### Explicit resume, reconciliation, and historical search

- **Explicit `/resume` continuation** ([resume.go](file:///D:/Freelances/gocode/internal/contextengine/resume.go)): `ResumeSession` restores the latest valid projection commit plus later events strictly after `SourceCursor`, persistent tasks (rebuilding stale/missing/ahead snapshots), root budget snapshot (unreset), and pending compaction schedules, while refreshing real instructions and measurements before inference.
- **Operation classification & fresh-approval retry guard** ([resume.go](file:///D:/Freelances/gocode/internal/contextengine/resume.go), [executor.go](file:///D:/Freelances/gocode/internal/tool/executor.go)): Distinguishes `no_start` (intent-only), `completed`, `failed`, `cancelled`, `read_only_interrupted`, `unknown_durable_start`, `unknown_legacy`, and `unknown_damaged`. Closes stale authorizations without replaying historical calls, reconciles unknown effects against the real workspace via observer, pauses for user input when undetermined (`NeedsUserPause`), carries an explicit no-exactly-once disclaimer, and requires fresh approval via `tool.WithFreshApprovalRequired(ctx)` even when running in `ModeFullAccess`.
- **Authorized historical literal search & paginated read** ([history_search.go](file:///D:/Freelances/gocode/internal/session/journal/history_search.go)): `HistorySearch` and `HistoryRead` return stable record IDs, `HistoryProvenance` (with `Historical: true` explicitly distinguishing historical evidence from current workspace code), and bounded allowlisted previews. Honors cancellation, bounds responses to `<= 50` hits and `<= 64 KiB` JSON, restricts child records to explicitly authorized same-session child scopes, and never discloses private data or unauthorized existence.

### Portable provider/model migration & CLI/TUI controls

- **Safe-boundary migration** ([migration.go](file:///D:/Freelances/gocode/internal/contextengine/migration.go)): `SwitchProviderModel` switches only at a safe turn boundary, preserves portable verbatim originals, task state, evidence refs, and generic summaries, strips incompatible reasoning/opaque continuation state (keeping opaque continuation only on compatible adapters), validates logical turns, recounts destination limits/caps, and refreshes scoped guidance. Any incompatibility restores the previous valid state unchanged.
- **Durable counters & budget continuity** ([budget.go](file:///D:/Freelances/gocode/internal/session/journal/budget.go)): Preserves `NoProgressCycles`, `L3Exhausted`, and root budget charges across restart and provider/model switches. `AddBudgetAllowance` extends limits without resetting existing usage, unsettled charges, or unresolved episode counters.
- **Commands** ([tasks_cmd.go](file:///D:/Freelances/gocode/internal/client/tasks_cmd.go), [tui.go](file:///D:/Freelances/gocode/internal/client/tui.go), [cli.go](file:///D:/Freelances/gocode/internal/client/cli.go)): Exposes `/tasks [list|create|show|archive|reopen|close]`, wires verification/unknown-operation/resume diagnostics into `/tasks`, `/context`, and `/resume`, and validates `/model` switches via `switchSessionModel`. No context rollback-as-undo command is exposed.

## Compatibility and downgrade

- Legacy v1 sessions remain readable and untouched on disk.
- New v2 journal record kinds (`task_updated`, `budget_allowance`) and optional `.tasks.snapshot.json` cache files are private (0600) and strictly versioned (`format_version: 2`). Older Phase 2A.2 builds that do not recognize `task_updated` or `budget_allowance` fail closed on unknown record kinds when opening a Phase 2A.3 v2 journal, while still retaining full read/write access to the untouched v1 session file for downgrade.

## Verification record

- **Base commit**: `e3d034e` on `practice/issue-28` (plus Phase 2A.2 hardening and Phase 2A.3 M4b changes)
- **Environment**: `go1.27.4 windows/amd64`, `Microsoft Windows NT 10.0.26300.0`, CPU `Intel(R) Core(TM) Ultra 7 165H`
- **Provider profile & permissions**: Offline deterministic scripted providers, read-only & full-access native tool workspaces, real v2 journal & budget storage. Zero paid API calls.
- **Automated checks run**:
  - `go vet ./...`: PASS
  - `go test ./...`: PASS (all packages, including architecture boundaries, `R02`, `R05`, `R09`–`R11`, `R14`–`R18`, fresh-approval override in `ModeFullAccess`, and `/tasks` + `/context` + `/model` client tests)
  - Offline benchmarks (`-benchtime=5x -count=3`, 3 repetitions × 5 ops, 0 failures/timeouts):
    - `B04_L1Reclaim`: median `14.13 ms/op`, tail `14.23 ms/op` (~87.0 KiB/op, 436 allocs/op)
    - `B07_L4RecoverableStop`: median `2.82 ms/op`, tail `3.18 ms/op` (~36.9 KiB/op, 152 allocs/op)
    - `B09_TaskContinuityResumeAndSwitch`: median `1.73 ms/op`, tail `2.16 ms/op` (~46.2 KiB/op, 361 allocs/op)
- **Unverified platforms / providers (required before final release sign-off)**:
  - Linux regression suite and Linux `-race` CI run (`gcc`/CGO is not installed on this Windows host; must pass in Linux CI).
  - Live paid provider endpoints (not exercised by offline deterministic verification).

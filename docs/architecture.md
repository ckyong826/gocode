# GoCode architecture — Phase 1A

Issue #2 owns scope and acceptance criteria. [Phase 1A evaluation](phase-1a-evaluation.md) owns the test plan. This page records module boundaries, ownership and decisions for the implemented foundation; it does not claim that later phases exist.

## Module and dependency map

| Module | Responsibility / public contract | Direct internal dependencies |
| --- | --- | --- |
| internal/provider | Provider, CompletionRequest, Stream and StreamEvent; no concrete model implementation | None |
| internal/provider/scripted | Test-only fixed response and strict request sequence; both share one stream implementation | provider |
| internal/testutil | Test-only temporary workspace and portable child-process helpers | None |
| internal/trace | Versioned metadata-only JSONL, validation, correlation and writer failure handling | None |
| evals/fixtures | Offline validation of the synthetic dataset, reference changes and independent tests | testutil (tests only) |
| internal/architecture | Automated production/test-support dependency checks | None |

Dependency direction: scripted → provider; eval fixtures → testutil. The future agent consumes provider abstractions and emits trace metadata; no agent or real adapter exists yet. The Go compiler rejects package import cycles. The architecture test rejects imports of scripted and testutil from production Go source (including build-tagged files); fixtures and vendor directories are outside that source scan.

## State ownership

| State / rule | Authority |
| --- | --- |
| Provider lifecycle and request/event shape | provider.go |
| Stream cursor, terminal flag and iteration error | scripted stream |
| Expected turns, consumed count and sticky mismatch | scripted Sequence |
| Run ID, sequence, turn state, pending calls, remapped call IDs and writer error | trace Recorder |
| Temporary workspace and cleanup | testing.TB / testutil.Workspace |
| Evaluation prompt, permitted changes, baseline, reference and acceptance | evals/fixtures/testdata/cases.json |
| Minimum harness Go version | root go.mod |
| Fixture language versions | individual fixture go.mod entries, deliberately independent of the harness toolchain minimum |

## Decisions

- **ADR-01:** Pull-based provider streams, single consumer, context cancellation; close belongs to the caller. No producer goroutine required. Synchronous callbacks will form the agent/client event boundary in 1B.
- **ADR-02:** Test doubles and fixture helpers are test-only. Sequence reuses the fixed provider's stream implementation instead of introducing a second iterator. Every call is checked for mismatch or excess before cancellation; a matching pre-cancelled call does not consume a turn.
- **ADR-03:** Trace is a synchronous single-run recorder. Only allowlisted metadata persists; IDs are generated/remapped internally. No external telemetry stack or raw content.
- **ADR-04:** Trusted offline fixture validation keeps original regression tests intact, validates independent acceptance on baseline and reference, and verifies the E05 regression detects the original bug. Candidate grading and isolation are not implemented here.
- **ADR-05:** Stdlib-first, Go 1.23.0 minimum. CI enforces formatting, tests, vet, Linux race detection, and the test-support boundary. No model calls or module downloads during normal tests.

## Deletion and duplication review

Fixed and sequential scripted providers represent distinct test semantics and share a single iterator; retain both. Workspace and subprocess helpers encapsulate portability and cleanup. Recorder owns validation, ID mapping and serialization rather than spreading these across callers. No parallel production implementation or compatibility shim was identified. Fixture Go versions are independent dataset contracts, not duplicate harness configuration.

## Progress and remaining tasks

- Phase 1A review remediation: strict cancellation-aware sequence checks, original regression preservation, E05 negative/positive verification, trace contract coverage, import boundary checks and architecture documentation. Verify CI for the remediation commit before maintainer approval or merge.
- Phase 1B (#3): message/tool request ownership and semantic comparison, blocked HTTP cancellation, actual agent terminal outcomes and trace-writer failure policy, permissions and process-tree cleanup.
- Phase 1D (#5): isolated candidate execution, independent grading and change/rubric enforcement, live baseline and budget.

Keep the architecture rules aligned with code as modules are added. Changes to approved contracts require a documented decision and matching tests; avoid speculative abstractions.

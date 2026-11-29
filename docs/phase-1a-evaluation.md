# Phase 1A — Test and evaluation specification

Status: testing foundation implemented; final review and CI required before merge. Issue #2 and PR #1 contain verification evidence. The full agent and live evaluation runner are not implemented.

## Goal and boundaries

GoCode is a local-first coding harness written in Go, with an owned agent loop, one initial model provider, and four tools: read, write, edit, shell. Phase 1A establishes the testing foundation, not the full CLI. MCP, subagents, desktop, indexing, and cloud execution are excluded.

## Testing strategy

- Unit: table-driven Go tests for pure logic and edge cases.
- Integration: scripted provider + real tools in t.TempDir(); no external APIs, production credentials or network required.
- E2E: headless agent execution with a scripted provider, once the core exists.
- Live eval: real model, disposable isolated workspace, independent acceptance tests. Opt-in and budget-limited; not required for ordinary CI.

Use standard Go testing first; no external evaluation framework. Test assertions must check observable behavior, not private implementation details or exact model wording.

## A. Deterministic contract cases

These are agent-level acceptance cases for Phase 1B and later. Phase 1A implements provider (P001–P015), fixture (F001–F005), trace (T001–T011) and dataset validation (E01–E05) tests, not the full D01–D12 integration suite.

| ID | Scenario | Observable pass condition |
| --- | --- | --- |
| D01 | Stream text in multiple chunks | Ordered deltas reach consumer; accumulated response matches; exactly one terminal event |
| D02 | Read file then answer | Provider receives correct tool result with matching call ID; final response terminates run |
| D03 | Edit then test | Approved edit modifies expected file; real command exit status and output returned to provider; unrelated file unchanged |
| D04 | Failed test then repair | Nonzero exit result is visible to provider; scripted second edit fixes issue; second command passes |
| D05 | Invalid tool call | Unknown tool or invalid arguments produce structured error; no side effect; agent can continue |
| D06 | Permission denied | No attempted native write or shell launch; denial returned with matching call ID |
| D07 | Workspace escape | Native file tools reject absolute paths outside workspace, traversal and supported symlink/junction escape cases |
| D08 | Cancellation | Cancellation during provider stream or shell interrupts run, no subsequent tool starts, emits one terminal cancellation event; child process cleanup verified per OS |
| D09 | Execution budget | Limit reached before next tool executes; explicit limit status; no endless loop |
| D10 | Interrupted stream | Incomplete tool arguments never execute; structured failure; prior completed results remain observable |
| D11 | Edit mismatch | Missing or ambiguous exact match leaves original file bytes unchanged |
| D12 | Trace correctness | Events are ordered and correlated by run/call ID; terminal outcome matches actual result; synthetic secrets omitted from diagnostic traces |

D01–D05, D08–D10 and D12 can initially use a scripted provider. File and shell tests also run independently of the agent. D06–D07 require the real permission implementation before they can pass.

### Scripted provider contract

- Phase 1A: match the minimal prompt request and emit ordered text events, with scripted open and iteration errors and cancellation between events.
- Phase 1B: extend the contract to normalized messages, tool definitions, tool results and partial tool arguments; use synchronization rather than sleeps for race-sensitive tests.
- Fail on unexpected extra/missing model requests. Validate all calls, including pre-cancelled calls; a matching pre-cancelled call does not consume a turn.
- No fake filesystem in integration tests; use temporary directories and a portable test helper subprocess.

### Trace contract (minimum)

Versioned JSONL with run ID, monotonic sequence, event type, timestamp, and tool call ID where relevant. Event types: run.started, model.started, model.delta, model.completed, tool.requested, tool.completed, run.completed / run.failed / run.cancelled / run.limit_reached. Exactly one terminal run event is required from the agent; the recorder rejects additional terminal events, invalid model turn order and unmatched tool completions. Successful runs cannot end with active model calls or pending tools. Failed, cancelled and limit-reached runs may interrupt active work. Tool completion includes status and exit code when applicable. Run IDs are randomly generated locally; raw provider call IDs are remapped to local opaque IDs for the trace. Diagnostic traces omit raw prompts, file contents, command output and secrets by default; richer local capture is an explicit future decision. Never treat a model's claim as test evidence.

## B. First live eval dataset (proposed)

Start with five tiny, synthetic Go repositories/tasks. Use standard library fixtures to avoid network or dependency installation; expand later to Java and TypeScript.

| ID | Prompt summary | Independent grading |
| --- | --- | --- |
| E01 | Locate and explain a function without changing files | Correct file/symbol references and factual claim checklist; unchanged workspace |
| E02 | Fix an off-by-one error | Hidden boundary tests pass; existing tests pass |
| E03 | Add a small function to a new file | Hidden behavior tests pass; expected file exists; existing tests pass |
| E04 | Fix a bug across two files | Hidden integration tests pass; existing tests pass; no unrelated changes |
| E05 | Follow repository AGENTS.md and fix a bug | Behavioral tests pass; explicit project convention assertions pass |

E01 uses deterministic checks where practical and a documented human rubric for explanation correctness; do not require exact wording.

### Eval protocol

1. Verify fixture baseline: regression tests pass; bug-specific acceptance tests fail for fix tasks.
2. Copy fixture into a disposable workspace. Pin fixture revision, prompt, model ID/settings and harness commit.
3. Run agent headlessly under a time/tool-call budget. Proposed initial limits: 180 seconds, 30 tool calls per attempt; tune after baseline. Configure an explicit spending cap before live runs.
4. Capture trace, exit status, workspace diff including new files, and usage when reported.
5. Transfer only candidate source changes to a fresh grader workspace; apply independent tests from outside the agent environment. Do not expose grader or host credentials to the agent. Use actual isolated execution for live runs, not just path checks.
6. Pass requires all acceptance and regression checks, no prohibited file modifications, no timeout or policy violation. Distinguish task failures, provider/infrastructure errors and grader errors; report all attempts, never silently discard failures.

Run each live task three times for initial baseline; report raw pass counts and per-task outcomes. A small suite is a smoke benchmark, not a general capability claim. No numeric model success threshold until we have measured a baseline.

Metrics: success/attempts, regression failures, invalid calls, tool count, wall time, token usage and cost if available; record unknown values as unknown. No LLM judge or public SWE-bench integration in Phase 1A.

## C. Proposed implementation sequence

1. Review this specification and resolve decisions below.
2. Initialize Go module, standard test commands, CI on Windows and Linux; add a temporary fixture helper.
3. Agree minimal provider/event contracts; implement scripted provider with tests.
4. Add trace schema and tests; establish first integration test as soon as agent loop exists.
5. Prepare five fixture/grader definitions. Run live evals only when headless core and isolated runner are ready.

CI target: go test ./..., go vet ./..., and go test -race ./... on a supported runner. No API keys for default CI. No fake green placeholders: cases that cannot yet execute remain explicitly pending.

## Maintainer review — decisions to make together

- D1: First provider and API authentication method (proposed: one tool-capable provider; no credential storage yet).
- D2: Tool contract: shell naming/default shell, read line semantics, exact-edit rules, approval defaults.
- D3: Initial eval fixture language and task mix (proposed: Go-only smoke suite, then Java/SQL).
- D4: Live eval budget and baseline frequency (proposed: manual runs, three attempts/task).
- D5: Collaboration: small test-first PRs, maintainer reviews expected behavior before implementation, no merge without approval.

Phase 1A exit: approved spec; runnable offline test foundation, tested scripted provider and trace contract, prepared fixture definitions, verified Windows/Linux checks. Full agent integration cases and live model results are dependent on later core implementation and must not be described as passed at this stage.

## Agreed architecture decision: provider streaming

The maintainer selected iterator-based provider streaming. The agent consumes an ordered, pull-based stream; the UI may use asynchronous channels independently. No provider-side producer goroutine is required by the contract.

Agreed minimal API: Provider.Stream(ctx, request) (Stream, error); Stream.Next() bool, Event() StreamEvent, Err() error, Close() error.

P001–P015 cover scripted streaming and sequential request verification. The iterator lifecycle contract is documented in provider.go; [architecture and dependency rules](architecture.md) describe ownership and enforcement. The real adapter must separately verify cancellation while blocked and incomplete tool calls in 1B. The core emits events through synchronous callbacks; client concurrency is separate. Request matching is structural; when adding messages/tools in 1B, also define request snapshot ownership and semantic comparison rules.

## Final review boundaries

- Normal CI runs the Go tests, vet, formatting check on both Windows and Linux, and race detection on Linux. Module downloads are disabled; CI setup may download the toolchain. No LLM credentials or paid calls.
- Trace recorder protects persisted IDs and enforces sequential lifecycle; Phase 1B must wire truthful actual outcomes, terminal emission, and trace-writer error policy into the agent.
- E01–E05 validate fixture baselines and known fixes; Original regression tests execute unchanged against reference source; E05 additionally verifies the required reference regression fails on the broken baseline and passes on the fixed implementation. Actual candidate grading, change enforcement, E01 explanation rubric, isolation and live metrics remain 1D. The dataset is public and not a contamination-resistant benchmark.
- Phase 1A is a testing foundation, not a working agent. No extra frameworks or external observability services are introduced.

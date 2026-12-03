# GoCode architecture

Issues #2, #3, #4 and #5 own scope and acceptance criteria. [Phase 1A evaluation](phase-1a-evaluation.md) owns the test plan. This page records module boundaries, ownership and decisions for the implemented foundation; it does not claim that later phases exist.

## Module and dependency map

| Module | Responsibility / public contract | Direct internal dependencies |
| --- | --- | --- |
| cmd/gocode | Process entry point, interrupt context, exit code | client |
| internal/client | CLI composition, asynchronous run controller, Bubble Tea terminal model, sessions, instructions, configuration and child environment policy | agent, provider, provider/openai, tool |
| internal/provider | Provider, normalized request/messages, tool definitions and stream events | None |
| internal/provider/openai | Chat Completions HTTP request encoding and SSE-to-normalized-event translation | provider |
| internal/agent | Bounded synchronous run loop, response assembler, client events and optional trace integration | provider, tool, trace |
| internal/tool | Native tool registry, strict argument preparation, permission executor, workspace and shell operations | provider |
| internal/provider/scripted | Test-only fixed response and strict request sequence; both share one stream implementation | provider |
| internal/testutil | Test-only temporary workspace and portable child-process helpers | None |
| internal/trace | Versioned metadata-only JSONL, validation, correlation and writer failure handling | None |
| evals/fixtures | Canonical case content and typed grading policies, strict validation, immutable selection snapshot and revision | None |
| internal/evaluation | Attempt lifecycle, validated changes, shared grading, isolated Docker backend, spend gate and effective evaluation limits | fixtures, agent, provider, tool |
| cmd/eval | Explicit opt-in evaluation CLI, report metadata and provider composition | fixtures, evaluation, provider/openai |
| internal/architecture | Automated production/test-support dependency checks | None |

Dependency direction: scripted → provider; evaluation → agent/provider/tool/fixtures. The agent consumes provider abstractions and calls tools only through the executor. The OpenAI-compatible adapter implements the provider contract. Optional tracing records only allowlisted metadata; the recorder never receives prompt, model text, tool arguments, output or raw provider IDs. The Go compiler rejects package import cycles. The architecture test rejects core-to-client/UI imports and imports of scripted and testutil from production Go source (including build-tagged files); testdata and vendor directories are outside that source scan. Evaluator/fixture imports are forbidden from all other production packages; evaluation cannot import client/UI; fixtures cannot import internal packages. This also prevents indirect fixture leakage through local production helper packages.

## State ownership

| State / rule | Authority |
| --- | --- |
| Provider lifecycle and request/event shape | provider package |
| Run-local conversation and validated completed history, context measurement, tool call budget, duplicate IDs and terminal outcomes | agent |
| HTTP authentication, request encoding, SSE framing, normalized event translation and provider request limits | provider/openai |
| Response block ordering, fragment assembly and completion validation | responseAssembler |
| Advertised definitions, trusted capabilities and private tool lookup | tool.Registry |
| Permission mode, approval, operation invocation and structured outcomes | tool.Executor |
| Stream cursor, terminal flag and iteration error | scripted stream |
| Expected turns, consumed count and sticky mismatch | scripted Sequence |
| Run ID, sequence, turn state, pending calls, remapped call IDs and writer error | trace Recorder |
| Persisted coherent conversation turns, session identity and locks | client session |
| Input history, approvals, scrollback, command routing and UI state | client terminalModel |
| Settings precedence and instructions | client configuration |
| Supported dialects, credential environment names and capability validation | provider/openai |
| Temporary workspace and cleanup | testing.TB / testutil.Workspace |
| Evaluation prompt, case kind, permitted changes, baseline diagnostics, reference, acceptance and required regression | evals/fixtures/testdata/cases.json |
| Actual case selection and revision | fixtures.Snapshot |
| Validated candidate edits and change report | evaluation change inspector |
| Grading policy interpretation | evaluation grader |
| Attempt lifecycle and effective evaluation limits | evaluation runner and Options |
| Container isolation and cleanup | evaluation Docker backend |
| Spend reservations | evaluation SpendGate |
| Minimum harness Go version | root go.mod |
| Fixture language versions | individual fixture go.mod entries, deliberately independent of the harness toolchain minimum |

## Decisions

- **ADR-01:** Pull-based provider streams, single consumer, context cancellation; close belongs to the caller. No producer goroutine required. Synchronous callbacks form the agent/client event boundary. Clients own concurrency.
- **ADR-02:** Test doubles and fixture helpers are test-only. Sequence reuses the fixed provider's stream implementation instead of introducing a second iterator. Every call is checked for mismatch or excess before cancellation; a matching pre-cancelled call does not consume a turn.
- **ADR-03:** Trace is a synchronous single-run recorder. Only allowlisted metadata persists; IDs are generated/remapped internally. No external telemetry stack or raw content.
- **ADR-04:** Trusted offline fixture validation keeps original regression tests intact, validates independent acceptance on baseline and reference, and verifies the E05 regression detects the original bug. Phase 1D migrates the trusted fixture controls to the same grader used by Docker; baseline diagnostics and full reference-suite checks remain test-only controls.
- **ADR-05:** Stdlib-first, Go 1.23.0 minimum. CI enforces formatting, tests, vet, Linux race detection, and the test-support boundary. No model calls or module downloads during normal tests; Phase 1C adds pinned Bubble Tea dependencies downloaded in a distinct verified setup step.

- **ADR-06:** The native tool executor resolves, decodes, prepares, authorizes and only then executes. Preparation does not perform side effects. Default mode allows read and asks for approval for write, edit and shell; absent approval denies. Full access is explicit and is not a sandbox. The registry snapshots advertised definitions and trusted capability metadata; permission decisions are capability-based and lookup is private. Unsupported capabilities are rejected at registration. The executor owns typed outcomes and verifies operation status, failure and exit-code consistency before projecting results to the model and client. Native tool schema conformance tests verify advertised fields, types, required arguments, minimum constraints and rejection of undeclared fields; native-specific constraints are tested directly. No generic schema framework is required. A registry public-surface test prevents direct resolution from other packages.
- **ADR-07:** Native file operations use workspace-relative slash-separated paths, check existing components for links and junctions, and recheck at execution. Go 1.23 path checks are not race-proof against hostile concurrent filesystem changes. Existing parent directories are required; write and edit use temporary-file replacement. Native read and shell results are bounded. Shell defaults to Bash on Linux and PowerShell on Windows. Linux shell commands own their process group until the group leader exits; remaining members are killed before the leader is reaped, including normal exit. Background commands are not supported on Linux. Cleanup preserves wait and signal errors and avoids signalling a group after waitid reports ECHILD (the leader is no longer waitable). Windows starts shell processes suspended, assigns them to a kill-on-close Job Object, checks cancellation immediately before resuming, and terminates/waits for job members on exit. Incompatible host job policies fail closed. Linux descendants that deliberately escape the group and other unsupported operating systems remain limitations. The shell reports the shell process exit code (PowerShell may normalize native command codes), not necessarily the original program code. Shell runs with the local OS user's authority.
- **ADR-08:** Each model interaction must complete explicitly, exhaust cleanly and close successfully before tool execution. Tool results are correlated by ID and appended to conversation history; call IDs cannot repeat in a run. Runs are sequential with default limits of 32 model turns, 64 tool calls and five minutes; each response is bounded at 4 MiB of event payload and 100,000 events. No partial execution of a batch exceeding remaining limits. No automatic replay or rollback.

- **ADR-09:** First real adapter uses the text/function-tool subset of OpenAI Chat Completions SSE. Configure model, full endpoint and API key explicitly; default endpoint is OpenAI, HTTPS required except loopback tests, redirects disabled. One choice per request. Finish reason plus `[DONE]` is required; `[DONE]` defines logical stream exhaustion and the caller still checks body closure. A missing marker, malformed data or unsupported event sequence fails the interaction. Text and calls are projected into Chat Completions' separate fields; arbitrary interleaving is not represented on its wire format. Tool-result failure is conveyed by a text prefix. No automatic retry. Per-request serialized cap is 8 MiB; per-frame cap 1 MiB; response wire cap 16 MiB / 100,000 frames; default completion token limit 8192 (configurable up to 32768). Byte caps are resource limits, not a model-specific context-window calculation. Unsupported API variants require separate adapters, not silent protocol fallbacks.
- **ADR-10:** `RunWithTrace` takes a fresh optional recorder per run and leaves writer ownership to the caller; `Run` remains unchanged. Record model completion only after normalized assembly, logical EOF and cleanup; use local correlation IDs and typed outcome metadata. Trace errors are fail-closed: stop before the next side effect, preserve execution and cancellation errors, and never pretend to roll back a completed action. No retry after a trace write failure. An incomplete JSONL trace is possible on writer failure. The synchronous writer adds backpressure and must itself return promptly; the client owns durable file lifecycle.

- **ADR-11:** Phase 1C.1 composes the existing synchronous agent in a thin CLI. Flags override provider/model environment defaults, keys come only from the selected provider environment variable, and cwd is validated before execution. No approval input yet; default mode fails closed. Full access requires an explicit flag and warns about unsandboxed execution. The client supplies a child environment excluding the two supported API key variables; this is not OS-level credential isolation. The shell accepts an explicit trusted environment snapshot (nil inherits for existing callers). Ctrl+C propagates through context. Terminal text strips control/format characters and output errors cancel execution. Client concurrency, interactive approvals and rendering are separate 1C increments.

- **ADR-12:** The client owns one goroutine per active run. A bounded FIFO delivers agent events and per-call approval requests; the worker is the only producer. Approval responses are one-shot, tied to an individual request, and cancellation releases both event backpressure and approval waits. The terminal result is published separately after the worker returns, so shutdown does not depend on delivering a final UI event. A client must consume the queue or cancel before waiting; an abandoned, uncancelled consumer can stall progress. Cancelled and runtime-limited runs may omit undelivered intermediate events. Event delivery uses the effective agent run context, not a separate client-only deadline. The core remains synchronous; no terminal UI dependency is introduced here. One-shot CLI uses the same controller without interactive approval.

- **ADR-13:** Use pinned Bubble Tea v1.3.4 (Go 1.23-compatible) and terminal-width helper for the client only. One receive command per active worker; the update loop owns mutable UI state. Preparation, save and session switching use serialized local I/O tasks with explicit ownership transfer and shutdown joins. Approval layouts are cached by request and width. Render styled streaming Markdown and exact edit replacement previews. Bounded stdout/stderr deltas share the existing client event pipeline and are correlated by call ID in the transcript. Completion replaces provisional streams with the canonical structured shell result; interrupted calls without completion are marked accordingly. No heavy renderer or UI-specific state in the core. Shutdown cancels and joins the worker before returning.
- **ADR-14:** The core exposes synchronous RunConversation with explicit history, instruction input, budget and completed history result. History is validated and historical tool pairs are never executed. Session append writes begin and complete/abort records, with per-session lock and recoverable final unterminated record. Store normalized history, not parsed display logs. Session records reject duplicate/unknown fields, invalid tagged payloads and invalid usage. Unix session directories and files must be private, including existing storage; Windows relies on directory ACLs. Session content is sensitive and separate from metadata-only tracing. Failed turns are not resumed; partial effects may remain.
- **ADR-15:** Load global, discovered Git repository-root and workspace-root AGENTS.md before each prompt, in increasing precedence, without duplicate files or widening executor permissions. Flags override environment provider/model and settings defaults; credentials environment-only. One canonical request constructor measures normalized JSON bytes before each request and completed conversation; resume uses the same measurement. The configurable cap rejects a request before sending it with a typed limit reason; show actual last provider-reported usage separately. No tokenizer or silent compaction. Built-in slash commands are client dispatch, not skills.

## Deletion and duplication review

Fixed and sequential scripted providers represent distinct test semantics and share a single iterator; retain both. Workspace and subprocess helpers encapsulate portability and cleanup. Recorder owns validation, ID mapping and serialization rather than spreading these across callers. No parallel production implementation or compatibility shim was identified. Fixture Go versions are independent dataset contracts, not duplicate harness configuration.

## Progress and remaining tasks

- Phase 1A: testing foundation merged.
- Phase 1B (#3): PR #8 merged native loop and tools. PR #9 adds the real HTTP adapter, metadata trace and offline end-to-end verification. Live API smoke is opt-in and requires credentials; do not claim a live verification until actually run. Windows job compatibility, detached Linux descendants, hostile filesystem races, lack of shell sandboxing and model-specific context/token budgeting remain documented limitations; review before release. The adapter enforces a serialized request byte cap before sending; no compaction in this phase.
- Phase 1D (#5 / PR #12): isolated evaluation implementation, canonical grader and opt-in CLI; actual paid model baseline remains outstanding. See [Phase 1D design](phase-1d-evaluation.md).

Keep the architecture rules aligned with code as modules are added. Changes to approved contracts require a documented decision and matching tests; avoid speculative abstractions.

- The Chat Completions adapter supports explicit OpenAI and DeepSeek dialects. Differences are confined to wire request encoding and final usage normalization; DeepSeek supports opt-in reasoning history, with active tool-loop compatibility validation before sending. See [verification](phase-1b-verification.md) for credentialed smoke configuration.

- Phase 1B completed and merged; user-reported live DeepSeek smoke passed. Phase 1C.1 adds the first CLI entry point. Issue #4 tracks remaining client work.

- Phase 1C PR #10 extends the headless CLI with the TUI, coherent local sessions, instruction discovery, context guard and slash commands. See [Phase 1C verification](phase-1c-verification.md) for manual and automated acceptance boundaries.

- **ADR-16:** Phase 1C.7 uses a typed, bounded transcript (assistant Markdown, provider reasoning, user, tools, output and info), cached Markdown per changed segment/width, Lip Gloss styling and run-scoped spinner ticks. Ctrl+O expands details. Model lifecycle events distinguish waiting, provider reasoning, answer streaming, tool request, approval and terminal status. Raw input is sanitized; only SGR styling survives Markdown rendering. DeepSeek reasoning is opt-in and stored as normalized reasoning blocks, distinct from answer text, within coherent local history; the DeepSeek wire adapter echoes reasoning in assistant messages for subsequent thinking requests. Thinking-mode tool responses without required reasoning fail before normalized stream completion and therefore before tool execution. No reason text in metadata traces, no simulated private reasoning, no changes to permission authority. Large Markdown blocks fall back to plain text. Live terminal/credentialed thinking acceptance remains separate from offline tests.

- **ADR-17:** Phase 1D reuses the real agent and native tools, delegates shell execution to Docker and grades in independent read-only containers. Typed case policies replace ID-specific rules. Trusted embedded reference controls exercise the same grader on the host; arbitrary candidate code never runs on the host. A validated snapshot hashes the exact selected case content; report separately records full source dataset revision. One change inspection produces permitted edits and the grading input; no second inspection or test-file replacement of original regressions. Evaluation options own candidate runtime and tool limit; fixed model-turn, shell and grading limits have distinct scopes. Provider identity and credentials are adapter-owned, while clients own defaults and spend policy. AST checks protect evaluator and production boundaries. No generic grading DSL, new package hierarchy, or sandbox/billing guarantee.

- **ADR-18:** Release update discovery is a client-only operation: the interactive UI starts a bounded asynchronous notification check, and an explicit top-level command reuses embedded native installers. No agent tool invokes the updater. Stable releases only; no credentials, paid model requests, automatic replacement or background service. Cache state is independent of session history. Windows running-image replacement requires platform smoke verification; the installer retains a recoverable previous image if necessary. Release package checksums are integrity checks, not signatures.

- **ADR-19:** Pre-release UX stays in the client: typed slash command catalog shared by help, menu and dispatch; composer layout shared by cursor navigation and rendering; workspace session picker reuses canonical session header validation and the existing asynchronous local I/O boundary. Tool summaries and compact/expanded output derive from the existing per-call transcript entry, not another agent event store. Active-run draft editing never submits a concurrent turn. Exact approval and session contracts are unchanged.

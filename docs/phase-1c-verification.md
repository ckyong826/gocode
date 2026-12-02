# Phase 1C — Client implementation and verification

## Design

- 1C.1: executable composition, configuration flags and one-shot streaming.
- 1C.2: bounded client event FIFO, one worker, one-shot correlated approval mailbox, terminal result independent of queue.
- 1C.3: Bubble Tea message-driven terminal model. One receive command at a time consumes the active worker. Rendering does not own authorization. Styled streaming Markdown via Glamour, bounded display scrollback, multiline input/history, paginated original arguments and exact replacement preview. No mouse support or general file diff engine. Terminal wrapping and slash completion remain MVP UX debt.
- 1C.4: session storage is client-owned. Core returns normalized complete history rather than reconstructing it from UI deltas. Each prompt writes a begin record; complete records append only the new coherent turn. Failed/cancelled runs write abort when possible; no tool replay. A truncated final record is discarded and repaired; other malformed records fail. Exclusive lock prevents concurrent writers; stale lock requires manual confirmation/removal. Session cap is 32 MiB. A failed/aborted turn can have modified files; its incomplete model context is not resumed.
- 1C.5: settings JSON (no key field), environment and flags; global, Git repository-root and workspace-root AGENTS.md are read in increasing precedence on each prompt. Each file is limited to 64 KiB; nested per-file discovery deferred. Instructions cannot grant tool access.
- 1C.6: normalized request byte measurement/cap, warnings at 80%, last model usage if reported, built-in slash commands. No automatic compaction: preserve all complete tool pairs and requirements until explicit retention design. /new starts fresh. Future skills can extend command routing without importing UI into the agent.

## Test evidence to verify

| Requirement | Tests |
| --- | --- |
| CLI config, default deny, child env, output failure | C001–C007 |
| Concurrent delivery, approval, cancellation, backpressure | C008–C011 |
| Complete history, valid ordered tool pairs, context overflow before request | H001–H003 |
| JSONL resume, partial tail, corrupt/locked/cross-workspace session | C012–C013 |
| AGENTS.md precedence | C014 |
| UI model streaming, approval and resume | C015 |
| Multiline, slash commands and cancellation while awaiting approval | C016 |
| One-shot continuation with fresh project instructions | C017 |
| Settings precedence, plaintext-key rejection | C018 |

CI includes Windows/Linux tests, formatting, vet, executable help smoke and Linux race detection. It downloads pinned dependencies using the public Go proxy and checksum database before running tests with GOPROXY=off. All model requests in these tests are scripted or local fake HTTP.

## Manual acceptance (not covered by headless tests)

Run the executable in a real Windows/PowerShell or Linux terminal with a configured provider, submit a harmless prompt in a disposable repo, check streaming and resize, deny a write, approve an exact edit, interrupt a run, exit and resume. Confirm the previous conversation is restored without re-executing its tools. Try /new, /model, /status and /exit. Do not use real secrets in prompts. Actual live model quality remains Phase 1D.

## Limits

No OS sandbox; native filesystem and child process limitations from Phase 1B remain. Provider credentials are not configuration/session fields; content may nevertheless contain arbitrary sensitive data. Session JSONL is not an encrypted vault. Diagnostic trace remains a separate core facility. Context cap measures serialized normalized request bytes (not exact provider token limits), and tool execution before a subsequent overflow is not rolled back. Failed-turn partial output is visible in the active UI but not restored as coherent history. Real terminal rendering, including Windows keyboard handling, requires manual verification. No skill engine, MCP, desktop, automatic compaction or token-specific model catalog.

## 1C.7 — TUI polish and provider reasoning

C019–C021 verify Markdown rendering, compact/expanded transcript, terminal control sanitization, display limits, spinner state and stale approval/tick handling. H004 verifies reasoning survives a tool loop and subsequent user turn; O010–O011 verify DeepSeek wire mapping and opt-in dialect validation. Manual acceptance: launch `gocode --thinking` with DeepSeek, check streamed reasoning, Markdown, spinner and tool approval; Ctrl+O switches detail views. Resume the session and check a follow-up with tools. Live reasoning-mode compatibility has not been established by the fake HTTP tests. Older non-thinking sessions may require /new. Reasoning history is sensitive local data.

## Architecture remediation (PR #10)

- C022 checks that the agent's own runtime deadline releases a backpressured client callback; terminal delivery is independent of the queue.
- C023–C025 cover strict session records, existing Unix permissions and inactive tagged payloads.
- C026 covers repository-root instruction discovery from a nested workspace; H005 checks canonical context measurement and typed overflow errors.
- Core-to-client/UI imports are rejected by the architecture test. Transcript truncation is indicated; it does not delete session data.
- Full CI and real-terminal acceptance remain required. The following tests cover the implementation; real-terminal and credentialed thinking-mode acceptance remain separate.

- C027 injects write, sync and size-cap failures after a simulated tool effect, verifying that only durable history resumes. O012 checks incompatible in-turn DeepSeek tool history before network transmission. Live provider acceptance is still separate.

- Windows shell ownership uses a suspended process assigned to a Job Object before resume; a Windows integration test exercises normal exit and cancellation. Incompatible host job policies fail closed. This is process lifecycle containment, not a sandbox.

- C028 verifies that local session I/O does not block resize and cancellation handling. Preparation, session switching and durable completion are serialized tasks; shutdown joins outstanding work before closing the session. OS filesystem calls themselves are not forcibly interruptible.
- N014 checks actual incremental shell output before completion, including denied execution. C029–C030 check call-correlated stdout/stderr, final reconciliation without duplicate output and display bounds. Output deltas are transient; the final structured outcome remains authoritative and persisted.
- O013 checks missing thinking-mode reasoning cannot trigger a native tool side effect, and valid reasoning survives a real tool follow-up in fake HTTP integration. N015 checks a cancelled suspended Windows process is not resumed. The final check reduces the cancellation window; it cannot make OS resume atomic with cancellation.

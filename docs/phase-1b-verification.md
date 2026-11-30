# Phase 1B — Verification and first real provider

PR #8 implements the headless core; PR #9 adds Chat Completions SSE and trace wiring.

## Provider configuration

Use `openai.New(openai.Config{Model: model, APIKey: key})` from trusted client configuration, not model arguments. Set Endpoint to a full compatible Chat Completions URL when needed. Only the text/function-tool subset is supported, with single-choice SSE, finish reason, optional usage and explicit [DONE]. HTTPS is required except loopback; redirects are rejected. No automatic retries. Keys are supplied by the caller, never hardcoded or recorded. This is an internal Go API, not a CLI yet.

The adapter bounds HTTP request/response bytes and asks for at most 8192 completion tokens per turn by default. Its byte cap is not the model's context-window or cost budget. A request that exceeds the cap is rejected locally, with the agent reporting a run limit; previously executed operations are not rolled back.

## Trace

Call `Agent.RunWithTrace(ctx, prompt, emit, recorder)` with a fresh `trace.NewRecorder(writer)`. The caller owns the writer. Trace events carry only lifecycle metadata and locally generated correlation IDs. Neither prompts, text, filenames, commands, outputs, raw provider IDs nor credentials are persisted. A writer error stops further work. If a tool already ran, its effects remain. A terminal trace write failure is returned rather than reported as a successful run.

## Offline verification

- D01: A001 / O001 — ordered streaming text.
- D02: L001 / O005 — real file read/write and correlated results.
- D03–D04: L001 / L005 — real file edit and shell failure/repair/verify.
- D05: V001–V003 / G003 / L008 — strict JSON and tool errors.
- D06: G001–G003 / N002 / N012 / L002 / TR006 — denied actions do not mutate files.
- D07: N004 / N008 — traversal, symlinks and Windows junctions.
- D08: A010–A011 / N009 / O004 / L010 / TR004 — cancellation of agent, subprocess and blocked network reads.
- D09: L003 / L006 / L007 / L013 / O003 / TR006 — run, batch, response and request limits.
- D10: A013–A016 / L004 / L012 / O002 / O005 — fragmented or incomplete tool calls never execute.
- D11: N003 — unique exact match required for edit.
- D12: recorder tests / TR001–TR006 / O005 — lifecycle, correlation, privacy and writer errors.

Run `go test -count=1 ./...`, `go vet ./...` and on Linux `go test -race -count=1 ./...`. Ordinary tests use fake HTTP and local fixtures only. CI should be green on Windows and Linux before merging.

## Opt-in live smoke

Set environment variables OPENAI_API_KEY and GOCODE_MODEL in your local shell (choose a Chat Completions model available to your key), then set GOCODE_LIVE_SMOKE=1 and run:

```sh
go test ./internal/provider/openai -run '^TestLiveSmoke$' -count=1 -v
```

This sends one short paid API request with a 128-completion-token cap and a 30-second deadline. Never put the key in source code or a PR. By default the test skips; offline CI success does not prove live API access.

## Deferred

No UI, persistent sessions, context compaction, MCP or subagents. No OS sandbox: approved shell commands can access OS-user resources, and detached processes may survive. Go 1.23 workspace checks are not race-proof against hostile concurrent changes. Windows descendant cleanup is not guaranteed. Live evaluation and model-specific context/cost tuning remain follow-up work.

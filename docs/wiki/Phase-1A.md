# Phase 1A — Testing and Evaluation Foundation

**Status:** Completed · [Issue #2](https://github.com/ckyong826/gocode/issues/2) · [PR #1](https://github.com/ckyong826/gocode/pull/1)

## Why build this first?

An AI coding agent is a normal software system that depends on a non-deterministic LLM. Testing every change against a real model is slow, expensive and difficult to reproduce. Before building the agent loop, we need deterministic tests for the harness and a separate way to measure actual coding performance.

## How we designed it

| Component | Why we need it | How it works |
| --- | --- | --- |
| [Provider abstraction](https://github.com/ckyong826/gocode/tree/main/internal/provider) | Avoid coupling the agent to a model vendor. | A Go interface returns a pull-based stream: Next, Event, Err, Close. Context controls cancellation; the caller owns cleanup. |
| [Scripted provider](https://github.com/ckyong826/gocode/tree/main/internal/provider/scripted) | Test without API calls or unpredictable responses. | A fixed mock streams known events. A sequence of expected requests and scripted responses simulates multiple model turns, detecting mismatches and missing or extra calls. |
| [Test utilities](https://github.com/ckyong826/gocode/tree/main/internal/testutil) | Exercise real files and processes safely in tests. | Go's t.TempDir creates independent workspaces and handles cleanup. The compiled test binary acts as a portable subprocess with predictable output and exit codes. Temporary directories are not security sandboxes. |
| [Trace recorder](https://github.com/ckyong826/gocode/tree/main/internal/trace) | Understand what happened during an agent run. | Versioned JSONL records ordered run, model and tool events; validates sequential lifecycles and remaps IDs. Raw prompts, code and outputs are excluded. |
| [Evaluation fixtures](https://github.com/ckyong826/gocode/tree/main/evals/fixtures) | Measure whether a coding task was actually solved. | Five synthetic Go tasks define prompts, initial workspaces, acceptance tests, permitted changes, rubrics and reference fixes. Offline tests verify broken baselines and working references. |
| [CI and architecture checks](https://github.com/ckyong826/gocode/blob/main/.github/workflows/ci.yml) | Prevent regressions and enforce portability. | Windows and Linux run gofmt, go test and go vet; Linux also runs the race detector. Architecture tests prevent production code importing test-only helpers. |

## Architecture at a glance

```mermaid
flowchart TD
    A["Future agent core (1B)"] --> P["Provider interface"]
    P --> S["Scripted provider (tests)"]
    P --> R["Real model adapter (1B)"]
    A --> E["Event callback (1B)"]
    E --> T["Trace recorder"]
    E --> U["TUI / metrics (later)"]
    F["Workspace and subprocess fixtures"] --> X["Harness tests"]
    S --> X
    T --> X
    D["Coding evaluation dataset"] --> V["Offline fixture validation"]
    D --> L["Independent live grader (1D)"]
    X --> C["Windows / Linux CI"]
    V --> C
```

We chose a synchronous, iterator-based core for predictable control flow. The future client can run the agent in a goroutine and distribute events to UI, tracing and metrics consumers. Event-driven does not automatically mean asynchronous; the current recorder is synchronous.

## Testing vs. evaluation

- **Harness tests:** Given known model responses, verify that the software behaves correctly.
- **Live evaluations (Phase 1D):** Given a coding task and a real model, verify that the result solves the task using independent tests and rubrics.

For a repair fixture, visible regression tests must pass before the fix, independent acceptance checks must fail, and both must pass after a known correct fix. The original regression tests are preserved. The dataset is public; it is a smoke suite, not a secret benchmark.

## Result

Phase 1A was merged after [successful Windows/Linux CI](https://github.com/ckyong826/gocode/actions/runs/46286947710): provider, fixture, trace, architecture and dataset validation tests passed. No LLM credentials or paid model calls were needed.

Next: [Phase 1B — Agent core, provider and tools](https://github.com/ckyong826/gocode/issues/3). The actual agent loop, real model integration, tool permissions and trace instrumentation are not implemented in 1A. Live candidate grading and execution isolation belong to Phase 1D.

Further reading: [Architecture decisions](https://github.com/ckyong826/gocode/blob/main/docs/architecture.md) · [Evaluation specification](https://github.com/ckyong826/gocode/blob/main/docs/phase-1a-evaluation.md).

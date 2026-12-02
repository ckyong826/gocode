# Phase 1D — Coding evaluation

Issue #5 is the scope authority. Phase 1C is merged at 1a2f468.

## Purpose

Measure observed coding behavior independently of the agent's final claim. E01–E05 are public synthetic smoke cases, not a hidden or representative benchmark. No TUI changes or new agent capabilities are introduced.

## Architecture and trust boundaries

The trusted evaluation controller loads the canonical embedded fixture manifest into a validated immutable snapshot. SHA-256 hashes canonical JSON of the exact selected cases, including ordering and grading policy; the CLI separately records the full source dataset's canonical revision. Only the case identity, task prompt, workspace, read-only policy and execution limits enter the candidate runner. Acceptance tests, rubric and known reference fixes are not exposed through candidate tools.

The real synchronous agent runs on the trusted host, using the existing normalized provider and native file tools scoped to a fresh disposable workspace. A trusted shell execution callback delegates shell commands to a separate Docker container with network disabled, a read-only root filesystem, no capabilities, no new privileges, bounded CPU/memory/PIDs and a non-root UID. Only its temporary candidate workspace is mounted writable; E01 shell uses a read-only mount. No API keys or other host environment variables are passed into containers. Model network calls happen on the host, not inside candidate commands. The trusted image must be a locally available immutable image ID.

Containers are created, started, inspected and removed for each shell invocation. A failed cleanup poisons the backend and prevents further candidate execution. Snapshot collection rejects nonregular entries, symlinks, duplicated file inodes, changed baseline permissions, nonportable filenames and oversized/nontext content. Snapshots are collected only after container cleanup. Final change inspection rejects disallowed edits, additions and deletions and supplies the grader with the permitted edits from that same inspection.

The independent grader creates a **different** fresh workspace for each named Go test, preserves original regression tests, overlays only permitted candidate source changes, then adds independent acceptance tests. Grader workspaces are mounted read-only with network disabled. The fixture's typed required-test policy (currently E05) checks the candidate regression fails against the broken baseline and passes against the fix. Explanation tasks (currently E01) use a manual factual rubric and no-change policy, never an automatic pass. The canonical grader is shared with trusted host reference controls, which also verify baseline failure diagnostics and the full reference suite. Host controls never execute model-generated code.

No arbitrary candidate code is executed on the host. This is a trusted local smoke-test environment, not a hostile-code security service: Docker relies on the host kernel/daemon, the writable candidate bind mount has no aggregate disk quota, and candidate code can attempt to game Go tests. Public fixtures are not contamination-resistant. Use a dedicated disposable Linux evaluation host for live runs. Do not run on a workstation containing valuable credentials or unrelated workloads. Linux non-root account with a trusted local Docker daemon is required; Windows can run the offline unit tests and may use a suitably configured Linux VM for execution.

## Run

Build from a clean Git checkout. Use a trusted Go 1.23 Linux image, record the actual local image ID. Reference control invokes no model:

```sh
go build -o /tmp/gocode-eval ./cmd/eval
docker pull golang:1.23.12-bookworm
IMAGE=$(docker image inspect --format '{{.Id}}' golang:1.23.12-bookworm)
/tmp/gocode-eval --reference-control --image "$IMAGE" --repeat 1 --out reference.json
```

Expected reference-control output: E02–E05 pass; E01 remains manual_review. These are controls, not model scores.

Live is deliberately opt-in and requires explicit provider/model, positive total reservation cap and conservative per-request worst-case cost in micro USD. One USD equals 1,000,000 micro USD. Determine the reservation from the model's maximum billable input/output and current undiscounted prices; do not guess. Set the selected provider's key in the host environment. The CLI does not run live without the explicit flag and limits. Example command shape (replace placeholders with approved values):

```sh
/tmp/gocode-eval --live --image "$IMAGE" --provider deepseek --model MODEL \
  --budget-micros TOTAL_CAP --request-reservation-micros WORST_CASE_PER_REQUEST \
  --repeat 3 --out baseline.json
```

Effective limits are defined by evaluation.Options and fixed distinct policy constants, shared by CLI and execution and recorded in the report. Default limits: 180 seconds per candidate attempt, 30 tool calls, 32 model turns, 4096 completion tokens per request, 60-second shell limit. Each independent grading check has a separate 90-second timeout. The spend gate reserves the worst-case charge before each request without refund on failure; vendor billing can differ if supplied prices/bounds are wrong. Optional input/output token prices enable estimated cost when all usage is reported, otherwise cost remains unknown. Report includes selected case IDs, exact selected-case hash, full source dataset hash, harness revision, binary SHA-256, provider/model, image ID, limits, duration, statuses, permitted candidate edits and manual-review answers. Reports may contain sensitive content and are not uploaded automatically. A process crash before final report sync can lose accumulated results. No paid baseline has been authorized.

## Verification

- E101–E105: canonical manifest and sorted change policy.
- E106–E109: independent grading, original regressions, E05 named test behavior, E01 manual rubric.
- E110–E111: repeat accounting and tool limits.
- E112–E113: isolation options and strict snapshot collection.
- E114–E116: no candidate self-grading, spending reservation, named-test output.
- E117: actual Docker isolation probe, inaccessible grader canary, scripted real agent shell execution, false success rejected and known fix accepted. Requires a trusted image ID via GOCODE_EVAL_TEST_IMAGE.
- E118–E120: immutable selected dataset, content-sensitive revision, policy independent of case ID, effective limits propagated to the candidate and rejection of uninspected grading input.
- Architecture tests forbid evaluator dependencies from production client/core, forbid evaluator-to-UI dependencies, and keep fixtures independent of the core.
- CLI opt-in tests reject missing mode, model or spend bounds.
- CI Linux isolated evaluation additionally grades all reference controls; normal Windows/Linux tests and Linux race detection remain credential-free.

No broad benchmark claims, public benchmark integration, LLM judge or dashboards. Actual model baseline (three attempts per case) remains pending explicit paid budget and execution on an approved isolated host.

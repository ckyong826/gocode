# Phase 1D — Coding evaluation

Issue #5 is the scope authority. Phase 1C is merged at 1a2f468.

## Goal

Measure observed coding behavior independently of the agent's final claim. E01–E05 are public synthetic smoke cases, not a hidden or representative benchmark.

## Design

The trusted evaluation controller loads the Phase 1A dataset from its canonical embedded manifest. The manifest hash pins the exact fixture revision. Only a copy of the workspace and task prompt should cross into the candidate environment. The candidate executable must not embed or mount the fixture manifest.

A separate isolated candidate backend returns a complete snapshot after stopping all processes. An inspector computes additions, modifications and deletions against the original workspace. The flat ASCII filename rule is intentionally restricted to this five-case suite; it is not a security sandbox.

A future grader receives only permitted candidate changes, reconstructs a fresh workspace with original regression files, and adds acceptance tests outside candidate control. E05 also needs the candidate regression to fail on the broken baseline and pass on the fix; E01 requires a factual human rubric. Never trust a candidate's assertion that tests passed.

## Increments

1. Canonical dataset loader and snapshot change policy (this PR).
2. Independent grading plan and result contract.
3. Offline runner with injected execution boundaries and metrics.
4. Real isolated candidate and grader backends, verified before arbitrary code execution.
5. Explicit opt-in live CLI with pinned settings and spending cap.
6. Approved baseline: three attempts per task, report all outcomes.

## 1D.1 verification

E101–E102 cover stable fixture loading, owned maps, malformed manifests, unknown/duplicate keys, unsafe filenames, path collisions and acceptance/reference separation. E103–E105 cover sorted changes, allowed additions/edits, prohibited deletion, and read-only file integrity. Phase 1A baseline/reference tests use the same loader.

The inspector works only on complete text maps. It does not establish that the collector is trustworthy, nor detect symlinks, hidden entries, permission changes, or out-of-workspace effects that were omitted by a collector. The isolation backend must independently enforce those requirements.

No live execution, paid API calls, agent scores or sandbox guarantees in 1D.1. Ordinary CI retains the trusted fixture tests. Proposed live limits remain 180 seconds, 30 tool calls, three attempts/task; provider and spending cap must be approved before paid runs.

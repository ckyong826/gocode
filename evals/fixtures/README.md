# Phase 1 coding smoke dataset

The five synthetic fixtures are defined in [cases.json](testdata/cases.json). Each case contains a prompt, an initial workspace (including regression tests), a permitted-change list, independent acceptance tests and/or a grading rubric, and for coding tasks a known reference fix.

## Separation

Only the workspace map and user prompt may be exposed to the evaluated model. The acceptance, reference, rubric and fixture manifest must remain outside its execution environment. This is a public smoke dataset, not a secret or contamination-resistant benchmark. The Phase 1D runner independently enforces file-change rules and uses separate Docker execution for candidate shell and grading.

## Offline dataset validation

Run `go test -v ./evals/fixtures ./internal/evaluation`. The tests create fresh temporary workspaces and check:

- E01–E05: visible baseline regression tests pass.
- E02, E04, E05: acceptance assertions fail on the broken baseline.
- E03: baseline acceptance fails specifically because Clamp is not yet implemented.
- E02–E05: original regression tests pass against reference source without any reference test-file overlays; the combined reference and independent acceptance tests also pass.
- Acceptance files are not part of the initial workspace, and reference changes touch only allowed files.

E01 uses a human-readable factual rubric plus a no-change constraint; E05 also has a convention rubric. The offline test checks that the required TestNormalizeNameWhitespace test fails against the broken baseline and passes against the reference fix. The manifest declares task kind, baseline diagnostic and required regression policy. The trusted reference controls and isolated evaluator share the canonical grading rules; E01 remains manual review. No agent or LLM is invoked here, and reference success is not evidence of agent effectiveness.

The fixture runner uses the local Go toolchain, stdlib-only modules, no module downloads and a timeout. These trusted offline tests are not a sandbox for arbitrary agent-generated code.

The fixture modules pin their own Go language version as part of the dataset contract. The harness toolchain minimum in the root go.mod may evolve independently; change fixture language versions only when deliberately revising the dataset.

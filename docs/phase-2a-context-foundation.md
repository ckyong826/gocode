# Phase 2A.1 — verification record

Baseline: `b4527327759f103f12f874c7be711f7664d97f21` (PR #26).
Candidate: PR #33. The baseline and candidate are built with the candidate
Go toolchain. The offline benchmark workflow copies the identical fixture
into the pinned baseline checkout. No paid API calls are permitted.

## Gates

- B01: small native edit, correct resulting bytes.
- B02: bounded literal search in a synthetic 300-file repository, evidence
  appears in the completed tool result.
- B14: nested scoped write, candidate must defer until the model has seen
  guidance; the deterministic scope tests enforce this and stale approval
  rejection. Benchmark records extra model round trips as deliberate cost.
- Proposed overhead investigation thresholds (before comparing benchmark
  results): median B01 <= 2x baseline, B02 <= 1.5x baseline. These are
  engineering investigation thresholds, not a performance claim. B14 uses
  an absolute safety gate rather than requiring parity with unsafe behavior.

Run ordinary Linux/Windows tests, vet, Linux race detector, security scan
and offline isolated evaluator. Benchmark results are separate from
functional CI; do not certify this phase without reviewing both.

## Migration and limitations

Session JSONL v1 remains the authoritative persisted transcript. Existing
reasoning fields are not migrated or discarded. The engine is a run-local
projection; v2 durability, rollback, compaction, task continuity, portable
migration and delegation remain later phases. An incomplete run retains
the last completed transcript; filesystem effects may remain.

The compatible adapters prepare a frozen wire request. Unknown model
metadata uses a conservative fallback; there is no guessed model catalog.
Flags: --context-tokens, --generation-tokens, --model-window,
--model-input-tokens, --model-output-tokens. Model-specific limits are
cleared when switching models/providers. The byte-based fallback is
deliberately pessimistic and is not a model tokenizer. The optional exact
count interface requires explicit caller opt-in; existing adapters do not
advertise a remote counter. Cache/hidden reasoning usage is not fabricated.

Scoped guidance is checked before action and again after authorization.
An arbitrary shell command cannot be completely path-scoped; existing shell
permission policy still applies. Native operations are not an OS sandbox,
and portable filesystem checks cannot eliminate every concurrent filesystem
race. Previously scoped evidence remains in the current v1 transcript.

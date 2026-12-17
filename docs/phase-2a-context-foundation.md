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
metadata uses the same 32 Ki-token input fallback for all adapters, regardless
of preparation support; the 256-token reserve leaves 32,512 effective tokens.
When verified window or input metadata exists, a zero local token cap uses
that profile (including windows above 128 Ki tokens), less the generation
allowance and fixed reserve where applicable. Explicit local caps remain
independently bounded at 2 Mi tokens.
There is no guessed model catalog.
Flags: --context-tokens, --generation-tokens, --model-window,
--model-input-tokens, --model-output-tokens. Model-specific limits are
cleared when switching models/providers. The byte-based fallback is
deliberately pessimistic and is not a model tokenizer. With reported usage and
an adapter-proven unchanged wire prefix/settings, admission uses the previous
actual input count plus added wire bytes and 32 tokens per new wire message.
The fixed 256-token reserve still applies. Missing usage, absent proof or a
changed prefix/settings requires the full conservative estimate. Legacy
adapters without a frozen-wire append proof do not use calibration. The optional exact
count interface requires explicit caller opt-in; existing adapters do not
advertise a remote counter. Cache/hidden reasoning usage is not fabricated.

Scoped guidance is checked before action, again after an interactive
authorization, and at the final native mutation boundary. Once explicit scoped
guidance has been delivered, base-only sibling scopes require explicit
observation even when the initial root guidance is unchanged.
An arbitrary shell command cannot be completely path-scoped; existing shell
permission policy still applies. Native operations are not an OS sandbox,
and portable filesystem checks cannot eliminate every concurrent filesystem
race. Previously scoped evidence remains in the current v1 transcript.

Review follow-up: repository-to-workspace ancestors are included in initial
and refreshed guidance. One full scoped instruction result is emitted per
pending scope/version; repeated calls receive correlated references and cannot
execute until a subsequent completed model response. Interrupted SSE streams
retain ErrProtocol compatibility and carry the incomplete-stream failure kind.

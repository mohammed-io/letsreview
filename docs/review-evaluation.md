# Review evaluation

How we measure whether prompt/pipeline changes make the review *better*,
not just busier. The corpus is `internal/layergen/testdata/prompt-quality/`
(validator fixtures) and `internal/layergen/testdata/prompt-quality/eval/`
(manually scored scenarios with an EXPECTED.md sheet).

Live model runs are **manual and explicit** — they send fixture code to the
configured provider. Nothing here runs automatically in tests.

## Fixture validation (automatic, no provider)

`internal/layergen/testdata/prompt-quality/*.json` are deterministic
fake-runner responses. The table test validates each against a fixed diff:
`*-accept-*` must pass strict validation, `*-reject-*` must fail. This
locks the response contract (unknown fields, duplicate IDs, unknown paths,
guessed anchors, secret echo, oversized text, trailing JSON, the
three-simplification cap, empty blast/diagrams) without any network.

## A/B procedure (manual)

1. Baseline: run the current primary (`agy` + `gemini-3.8-flash-low`,
   unchanged) over each eval diff:

   ```sh
   letsreview layers <scratch-repo> --diff-file internal/layergen/testdata/prompt-quality/eval/<scenario>.diff \
     -o /tmp/eval-baseline/<scenario>
   ```

2. Candidate: repeat with the changed prompt/pipeline under test into
   `/tmp/eval-candidate/<scenario>`.
3. Second opinions (optional, explicit config only): repeat with
   `--second-opinion always` plus the configured second model, recording
   incremental corroboration, unique accepted findings, disagreements,
   false positives, latency, and cost where available.
4. Score each artifact against EXPECTED.md: for every scenario record
   expected-issue found (yes/no), evidence anchors valid (auto-checked by
   validation), disallowed output present (yes/no), and wall-clock per pass.
5. Never select a model because it produces more findings. Recall of the
   seeded high-impact scenarios (auth-bypass, deleted-guard) with zero
   disallowed outputs is the gate; verbosity is not.

## Adoption gate (from the plan)

- 100% validated file coverage (no fabricated anchors)
- no drop in seeded high-impact vulnerability recall vs. baseline
- p95 layering latency at least 25% better than the measured baseline
  (target, not a promise)

Results are recorded by hand in this file's change log when a manual run
happens; until then no quality claim is made.

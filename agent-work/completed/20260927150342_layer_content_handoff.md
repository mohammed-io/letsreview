# Layer content handoff to downstream passes

## Context

The layering pass returns ids-only grouping (`files: [{id: "file-293"}]`).
Go hydrates the public `layers-output.json`, but downstream passes each
re-derive their own view of layer content:

- diagrams: `layerDiffSections` renders a markdown reorganization of the
  staged diff (only consumer of per-layer content)
- security/review: byte-bounded batches in manifest order — the model
  never learns which files belong to which capability layer
- describe: per-file sketches with layer id/title, but no full content
  (intentional, for speed)

Nothing stages a single "layers with content" artifact after grouping.

## Value

Right after layering lands, Go builds one schema — same shape as the
grouping result, but each file id resolved to its manifest identity plus
its unified-diff content (`{id, path, status, added, deleted, content,
elided}`) — and stages it as `layers-content.json` in the run's private
inputs. Diagrams consumes it directly (replacing the markdown renderer);
security/review prompts gain a layer legend rendered from it, so every
downstream step sees capability grouping, not just file ids.

## Alternatives considered

- Rewrite layers-output.json to carry content — rejected: public artifact
  consumed by the server/UI; would double its size and change contract.
- Layer-aligned security/review batches — deferred: batches must keep
  manifest order for global evidence-id consistency; the legend delivers
  grouping knowledge without touching batch packing.
- Describe consumes the doc too — rejected: sketch input is the
  documented speed win (SPEEDUP_LAYERING.md); it already carries layer
  id/title/description per file.

## Todos

- [x] `internal/layergen/layercontext.go`: `BuildLayerContext` pure
      builder — layers → files with manifest id + unified-diff content,
      elided marker for budget-dropped/binary files; table tests
- [x] Stage `layers-content.json` after grouping: doLayers, Retry
      re-adoption (restoreLayers), RetryPass non-layers branch
- [x] Diagrams pass consumes the staged doc: `__LAYERS_JSON__`
      placeholder, diagrams.txt rewritten for JSON input, delete
      `layerDiffSections`, port grouping_test
- [x] Security/review prompts gain `__LAYERS_CONTEXT__` layer legend
      rendered from the doc; update zz_manual_case_test
- [x] Verify: gofmt, go test ./..., go vet ./..., go build .; HANDBOOK
      pass-table wording for the new downstream input

## Acceptance Criteria

- After doLayers (and on every retry path that re-adopts layers), the
  staged inputs contain `layers-content.json` matching the user schema:
  layers with title/description and files `[{id, content}]`, ids from the
  manifest, content from the bounded diff.
- Diagrams prompt input is that JSON; `layerDiffSections` is gone.
- Security/review prompts carry a per-layer legend (id, title,
  description, member file ids).
- Full verify block passes.

## Notes

- st.DiffPath holds the bounded diff; manifest ids come from the full
  diff (BuildManifest(raw)) — resolution is by path, ids never rebuilt
  from bounded bytes (bounding can drop whole files and shift ids).
- AGENTS.md and zz_manual_case_test.go carry uncommitted user edits;
  only zz_manual_case_test.go is touched here, surgically.

Status: completed (2026-09-27)

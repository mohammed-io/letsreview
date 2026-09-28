# Per-layer JSONL analysis inputs

Status: in_progress; follow-up verification

Follow-up (2026-09-28): user requested one agent invocation per analysis
pass. Security, Review, Diagrams, and their optional second opinions now
stage every bounded layer JSONL part and reference all of them in one prompt
(`@inputs/...jsonl` for agy). One response is validated against the complete
supplied evidence/layer set. Fixture tests assert one invocation and multiple
authorized JSONL references. Full Go tests, vet, and build passed. The live
server has not been restarted or rerun for this follow-up.

Follow-up (2026-09-28): the user launched a new `main..HEAD` run from the UI.
SQLite run 24 confirms the per-layer JSONL inputs contain real diff/code,
including `ShareDialog.tsx` and `AppShell.tsx`; Review returned `empty:true`
for the affected batches. The Describe pass completed while sibling passes
were still running, but the DB Layers artifact still contained only the
grouping output, so the UI showed no hunk summaries. Rename input files
with readable layer titles and publish Describe's artifact at pass completion.
The current run's completed Describe file held 194 hunk summaries while its
DB artifact held zero; a conditional, backed-up update published that already
generated artifact to SQLite, and Chrome confirmed summaries in Layer 1.
The current Review/Security agents use `gemini-3.8-flash-low`; a stronger-model
manual replay was rejected by automatic approval review pending explicit
authorization for external code sharing and model cost.

The current project run has 359 files: Security/Review consume a 556 KB bounded diff with 281 elisions plus a separate layer legend and both return empty candidates; Diagrams consumes one 651 KB JSON line and returns no JSON on four attempts. Replace those cross-file payloads with per-layer, bounded JSONL records carrying trusted layer/file/hunk/evidence IDs and actual unified diff content. Invoke the model per bounded layer batch and merge validated outputs. Preserve partial successes and retain full manifest authority. Avoid altering unrelated user changes.

- [x] Reproduce and test JSONL content/coverage and per-layer invocation behavior.
- [x] Implement per-layer JSONL delivery for Security, Review, Diagrams and second opinions.
- [x] Sync docs and input inspector expectations.
- [x] Verify with targeted fixture, full Go checks, and Chrome DevTools MCP. The rebuilt app renders the exact project and its Security input inspector shows named per-layer JSONL files. The original :55492 server now runs the rebuilt binary with its original `main..HEAD` scope, without auto-generation. Live findings still need a fresh retry; automatic approval review rejected that model run because it sends repository content externally, despite the user's generic "continue" reply.

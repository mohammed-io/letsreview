# qalamio61_prompt_delivery

## Status: completed

## Context
QALAMIO-61, last open child of QALAMIO-59: generalize prompt delivery behind a
per-harness capability instead of agy-only @refs. Before this change agy staged
bulky payloads as @inputs/<name> files while codex/opencode received the whole
prompt inline in argv (capped by ARG_MAX, at risk of the same silent relay
truncation that broke agy in QALAMIO-60).

## Value Proposition
Every supported harness gets a prompt transport that matches its CLI: codex
pipes the prompt via stdin (no argv limits; `codex exec` appends it as a
`<stdin>` block), opencode reads it from one staged file attached via
`run -f` (argv stays tiny), agy keeps proven fileRef staging. Small payload
slots (layering index) skip staging everywhere, cutting the model's file-read
round trip on the fast layering pass.

## Alternatives considered (with trade-offs)
- Stage payload files for codex/opencode too: rejected — both CLIs accept the
  full prompt directly (stdin / -f attachment), so extra files would only add
  model file-read round trips.
- Decide inline-vs-staged per rendered prompt instead of per slot: the slot
  budget (16KB with headroom under the 32KB argv budget) achieves the same
  guarantee in the one place that sees the bytes (bootstrap.promptPayload).
- argv budget for opencode attach: unnecessary — the prompt never rides argv;
  the final-prompt check would measure nothing.

## Todos
- [x] PromptDelivery type + caps table (agy=fileRef, codex=stdin, opencode=attach)
- [x] deliveryPlan/argsFor per-mode budgets (argv 32KB, stdin 1MB runaway guard)
- [x] execBounded stdin pipe (streaming sink + graceful cancel intact)
- [x] run() stages attach prompt as 0600 pass-scoped file in inputs/
- [x] promptPayload slot rule in one place; fileRef-only notice/read grants
- [x] OnPassInputs captures the attached prompt file for attach mode
- [x] Tests: capability table, per-mode argv/stdin, execBounded stdin + cancel,
      budget edges, policy grant scoping under the new rule
- [x] HANDBOOK "Prompt delivery (per-harness modes)" section
- [x] Gates green; single commit

## Acceptance Criteria
- Gates `go test ./... -count=1 && go vet ./... && go build .` green: yes
  (test=0 vet=0 build=0, gofmt clean, 9 packages ok)
- Capability table + per-mode tests + stdin test: yes
- HANDBOOK harness section updated: yes
- Single commit `feat(layergen): per-harness prompt delivery modes (QALAMIO-61)`;
  AGENTS.md / docs/agents/ / agent-work/ never staged: yes
- Real-harness smoke: codex stdin PROVEN live (canary "MANGO-61" echoed back
  through RunnerConfig.run). opencode attach quota-blocked (provider.auth 403 /
  provider.quota 402 on two providers) — but opencode accepted the attach argv
  live (session created, model resolved) before the provider wall; stub test
  proves staged-file + argv + JSONL-unwrap end to end. agy unchanged (covered
  by the existing suite), not required by the ticket.

## Notes
- execFor stamps cfg.pass so the staged prompt filename is pass-scoped
  (prompt-<pass>.txt): the parallel tier shares one inputs/ directory.
- promptPayload inlines slots <= maxInlineSlotBytes (16KB) for ALL harnesses;
  fileRef harnesses stage bigger slots; stdin/attach always ride the prompt.
- isAgyRunner generalized to runnerCaps + fileRef-mode check; existing call
  sites unchanged.

# QALAMIO-71 — Rewrite security prompt around credible attacker paths

## Context
The security prompt carried a long vulnerability catalogue and local-app
examples, biasing findings toward named classes and producing plausible
warnings without a credible attacker path.

## Todos
- [x] Replace catalogue with changed-trust-boundary reasoning; no stack or
      architecture assumptions beyond supplied evidence
- [x] Seven-part publication rule (capability, controlled input, entry
      point, missing defense, target, impact, fix) + falsification pass
- [x] Kept: full changed-material coverage, no-secret-echo, no weakening
      controls, schema/preconditions/remediation/verification/empty marker
- [x] Rubric tests extended: attacker-path markers, no catalogue markers,
      no architecture assumption (shared TestReviewPromptCarriesPublicationRubric)
- [x] Server restart fixture updated to the exact-line contract (QALAMIO-75)
- [x] go test ./..., go vet, go build — green (4402B -> 3942B template)

## Acceptance
Security concerns publish only with a complete attacker path across the
changed trust boundary; catalogue- and example-driven bias removed.

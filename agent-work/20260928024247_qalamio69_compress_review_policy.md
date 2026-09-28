# QALAMIO-69 — Compress shared review instructions without weakening safeguards

## Context
Every review pass rendered policy + template, and the pass templates repeated
the policy's read limits, trust rules, evidence rules, and output constraints
(all five templates carried the same "read only those files; do not run
commands" block; review/security repeated untrusted-evidence framing,
evidence-id rules, and quota/empty rules).

## Value Proposition
Single authoritative policy: rules stated once, pass prompts focus on their
task, no drift between duplicated copies, smaller rendered prompts inline or
staged.

## Alternatives Considered
- Leave duplication, shorten only the policy — rejected: template copies would
  still drift and re-widen scope.
- Merge policy into each template — rejected: five copies of the safety rules.

## Todos
- [x] Rewrite prompts/review-policy.txt as the single authority (untrusted
      inputs, exact read grants, forbidden actions, evidence provenance,
      JSON-only output, secrets, injection resistance)
- [x] Dedupe review.txt, security.txt (drop read-rules paragraph, untrusted
      framing, evidence-id/quota repetition; keep schema mechanics: empty
      marker, primaryLine, confidence handling, security no-echo rule)
- [x] Dedupe layering.txt, describe.txt, diagrams.txt read-rules sentence
- [x] Seam tests: TestSharedPolicyIsSingleSource (policy once per rendered
      prompt, both delivery modes, no template repetition, grants listed);
      TestRenderPromptPrependsPolicyOnce reworked to wrap-insensitive
      constraint assertions instead of exact prose
- [x] go test ./... , go vet ./... , go build . — all green

## Acceptance Criteria
- Rendered prompts carry the policy exactly once with the read-exceptions
  heading; staged mode grants only staged payloads (existing seam tests).
- All safety constraints verifiably present in every rendered prompt.
- No safeguard removed; policyHash changes by design.

## Notes
Ticket can precede 70/71 (it does). Preserved uncommitted user changes
(HANDBOOK, README, mcp/server.go+test, App.tsx, outside.ts).

# inject_pass_read_exceptions

## Status: completed

## Context
agy file references require file reads; current shared policy and pass prompts forbid them. Inject exact per-invocation staged file exceptions into the policy.

## Value Proposition
Agents can read their supplied inputs while commands, edits, unrelated files, and repository searches remain prohibited.

## Alternatives Considered
Removing all read restrictions grants excessive scope. Inline payloads exceed CLI limits. Exact host-generated exceptions preserve scoped file delivery.

## Todos
- [x] Add failing tests for per-pass exceptions, inline defaults, and second opinions.
- [x] Inject policy exceptions and reconcile pass prompts and delivery notice.
- [x] Sync docs; verify a real agy synthetic run with rendered policy.
- [x] Run full tests, vet, build, review and archive.

## Acceptance Criteria
Every staged payload referenced by each invocation is explicitly allowed; inline inputs grant no reads; untrusted input references never grant access; all required checks pass.

## Notes
User explicitly approved this design. Existing input-inspector work and user diagnostic files are preserved.

## Verification
All Go tests, vet, and build passed. Tests used localhost permission and process-local commit.gpgsign=false for fixture repos. Real agy with sandbox and slash commands disabled read a synthetic staged diagrams payload under the rendered policy and produced a diagram. Independent review found no actionable issues. Docs synchronized. Running server was not restarted.

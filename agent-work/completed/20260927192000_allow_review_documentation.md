# Allow project documentation in review

Status: completed

User requests AGENTS.md, standards, and Markdown documentation as readable review context, with execution prohibited. Copy Git-visible Markdown into the private input snapshot and inject its exact paths into every invocation. Permit reading and applying review standards; never let documents authorize commands or override policy. Preserve existing concurrent work.

- [x] Test documentation snapshots and all invocation permissions.
- [x] Stage documents, adjust policy and docs.
- [x] Verify tests, vet, build and archive.

User also requested a shorter policy and investigation of misplaced findings. Confirmed persisted REV-1/REV-2 use hunk starts 304/173 instead of offending code 333/190; UI sends context anchors to header. Add verified primaryLine for new-side candidates and render visible context anchors inline.

Verification: all Go tests, vet, and build passed; UI typecheck and production build passed. Read-only review found no actionable issues after retry snapshot and Codex cwd fixes. Shared policy is 185 words. Chrome DevTools is unavailable, so browser verification remains unavailable. Server not restarted; stored finding anchors were preserved and require Review rerun.

# Issue tracker: Linear

Issues and specs for this repo live in Linear. Use the Linear MCP tools for all operations.

Workspace: **Qalam I/O** (`https://linear.app/qalam-io`)
Team: **Qalam I/O** (use `team: "Qalam I/O"` when creating issues)

GitHub remote (`mohammed-io/letsreview`) is code hosting only — do not use `gh issue` for planning.

## Conventions

- **Create an issue**: `save_issue` with `team: "Qalam I/O"`, `title`, `description` (Markdown) and the correct project name.
- **Read an issue**: `get_issue` with id or identifier (e.g. `QAL-123`), including comments.
- **List issues**: `list_issues` with `team: "Qalam I/O"`, plus `query`, `state`, `label` filters as needed.
- **Comment on an issue**: `save_comment` on the issue id.
- **Apply / remove labels**: `save_issue` with `addLabels` / `removeLabels` (see `triage-labels.md` for the five canonical roles).
- **Set state / assign**: `save_issue` with `state` (e.g. `Todo`, `In Progress`, `Done`) and `assignee` (`"me"` for self).
- **Close**: `save_issue` with `state: "Done"` plus a closing comment explaining the outcome.

## When a skill says "publish to the issue tracker"

Create a Linear issue in team `Qalam I/O` via `save_issue`.

## When a skill says "fetch the relevant ticket"

Read the Linear issue by identifier (user will pass e.g. `QAL-123` or a URL). Fetch comments and labels too.

## Wayfinding operations

Used by `/wayfinder`. The **map** is a parent issue with **child** sub-issues as tickets.

- **Map**: a Linear issue labelled `wayfinder:map`, holding the Notes / Decisions-so-far / Fog body.
- **Child ticket**: a sub-issue with `parentId` set to the map (`save_issue` with `parentId`). Labels: `wayfinder:<type>` (`research`/`prototype`/`grilling`/`task`). Once claimed, assign to the driving dev.
- **Blocking**: native `blocks` / `blockedBy` relations on `save_issue`. A ticket is unblocked when every blocker is `Done`/`Canceled`.
- **Frontier query**: list the map's open children, drop any with an open blocker or an assignee; first in map order wins.
- **Claim**: set `assignee: "me"` — the session's first write.
- **Resolve**: comment the answer on the child, set state `Done`, then append a context pointer to the map's Decisions-so-far.

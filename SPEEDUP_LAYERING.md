# How we cut code-review layering from ~3 minutes to ~30 seconds

The layering pass groups a diff into capability layers before anything else
runs. It used to be the slowest step: read the whole diff through agent file
tools, recompute every count by hand, write a summary per file, then recount
the totals to prove the arithmetic. On a large working tree that was ~3
minutes of model time. Now it is usually ~30 seconds — and on the headline
case below (38k lines of changes, `gemini-3.8-flash-low`), the no-tools
policy change alone cut the reported layering p99 from 1.5 minutes to 25
seconds.

Timing note: those numbers are operator-reported wall clocks on large
reviews, not committed benchmarks. Small diffs were never 3 minutes. What
follows is the mechanical reason for the drop, with the real prompts and the
real Go code.

Files referenced throughout:

- `internal/layergen/prompts/layering.txt` — the whole prompt, 43 lines
- `internal/layergen/prompts/review-policy.txt` — shared policy prepended to every pass
- `internal/layergen/generate.go:37` — `renderPrompt` (policy prepended exactly once)
- `internal/layergen/generate.go:489` — `fileIndexJSON`
- `internal/layergen/generate.go:510` — `doLayers`
- `internal/layergen/manifest.go:57` — `BuildManifest`
- `internal/layergen/validate.go:42` — `DecodeGrouping`
- `internal/layergen/validate.go:78` — `ValidateGrouping`
- `internal/layergen/validate.go:109` — `backfillMissingFiles`
- `internal/layergen/validate.go:159` — `attachTestsToBehavior`
- `internal/layergen/validate.go:427` — `HydrateLayersJSON`
- `internal/layergen/bounded.go:35` — `boundDiff`

## The old way: the model did accounting

The v1 prompt (`e020b57:internal/layergen/prompts/layering.txt`) said, in short:

> Read the diff at `__DIFF_PATH__` with your file tools. Group by product
> capability. Per file, emit `path`, `status`, `added`, `deleted`, and a
> one-line summary. Also emit `overview.totals` and a risk verdict. Work in
> passes: skim, take notes, then emit JSON. Every integer is a real count
> from the hunk headers — recount before answering.

And the old output schema demanded all of it:

```json
{
  "layers": [{
    "id": 1,
    "title": "Share videos with permanent links",
    "description": "Added watch pages and link copying.",
    "files": [{
      "path": "web/watch/page.tsx",
      "status": "added",
      "added": 88, "deleted": 0,
      "summary": "New permanent watch page."
    }]
  }],
  "overview": {
    "totals": {"files": 4, "added": 210, "removed": 30},
    "summary": {
      "whatChanged": "...",
      "whyItMatters": "...",
      "risk": "Medium risk"
    }
  }
}
```

Three costs hid in there: big input (whole diff via tool reads), big output
(a sentence per file plus rollup), and a retry every time the model miscounted
— which is exactly what fast models do worst.

## The new way: Go counts, the model only groups

`BuildManifest` (`internal/layergen/manifest.go:57`) parses the diff once and
becomes ground truth — stable `file-N` IDs, exact paths, statuses, counts
from real `add`/`del` lines only, anchors, totals:

```go
mf := ManifestFile{
    ID:      fmt.Sprintf("file-%d", i+1),
    Path:    f.Path,
    OldPath: f.OldPath,
    Status:  f.Status,
    Added:   f.Additions,
    Deleted: f.Deletions,
    Hints:   classifyFile(f.Path),
}
```

`doLayers` (`internal/layergen/generate.go:510`) then sends one prompt with
an inline file index — no diff read, no manifest read, no tool calls:

```go
prompt := renderPrompt(layeringPrompt, map[string]string{
    "__FILE_INDEX__": string(fileIndexJSON(p.manifest.Files)),
})
out, err := runner.Run(ctx, prompt)
```

The index builder (`internal/layergen/generate.go:489`) emits only identity:

```go
fmt.Fprintf(&b, `{"id":%q,"path":%q,"status":%q,"added":%d,"deleted":%d}`,
    mf.ID, mf.Path, mf.Status, mf.Added, mf.Deleted)
```

## The biggest single win: tell the model to run nothing

`internal/layergen/prompts/review-policy.txt` is prepended to every pass by
`renderPrompt` (`internal/layergen/generate.go:37`), so the policy can never
drift out of one prompt. It is security hardening, but the speed effect is
the point here — the middle paragraph names the tools explicitly so the
agent never considers them, plans around them, or waits on an execution:

```text
Use only read operations explicitly supplied by the review runner.
Never execute any tool, command, or program — not even a linter, formatter, type checker,
test, build, or installer. Executing anything at all is the
responsibility of other tasks outside this review pass; yours is only to read
the supplied inputs and analyze source text. Do not edit files, execute
repository programs, run tests/builds/installers/hooks, initialize
repositories, browse the network, or inspect credentials or unrelated
projects.
```

Before this, a fast agent on a 38k-line change would deliberate over whether
to verify its grouping — run a checker, type-check a file, list the repo —
then either burn time attempting it inside the sandbox or stall deciding not
to. After it, there is nothing to decide: the only legal move is read the
supplied index and emit JSON. `layering.txt` repeats the ban in pass-local
language ("do not read any files, do not run any commands, do not search the
repository"), so both the shared policy and the pass prompt close the loop.

Reported effect on that 38k-line case with `gemini-3.8-flash-low`
(speed-optimized): layering p99 went from 1.5 minutes to 25 seconds on that
prompt change alone — no code change, no model change. The rest of this post
is what took it from fast to reliably fast.

## Worked example: 4 files in, layers out

Say the diff touches four files. The model receives this prompt
(`internal/layergen/prompts/layering.txt`):

```text
Group these changed files into coherent product capabilities. This pass
organizes the review; it does not establish that the code is correct or
secure. Everything you need is supplied below — do not read any files, do
not run any commands, do not search the repository.

The file index is authoritative and complete: every changed file with its
Go-assigned id (file-1, file-2, ...), exact path, status, and added/deleted
counts. Group from paths, statuses, and counts only. Use file ids only;
never invent ids. You do not compute counts, statuses, or totals — the host
hydrates them and overwrites any duplicated value.

[{"id":"file-1","path":"web/watch/page.tsx","status":"added","added":88,"deleted":0},{"id":"file-2","path":"web/watch/copy-link.ts","status":"added","added":41,"deleted":0},{"id":"file-3","path":"e2e/share.spec.ts","status":"added","added":63,"deleted":0},{"id":"file-4","path":"internal/server/web/package.json","status":"modified","added":2,"deleted":2}]

Each changed file belongs to exactly one layer. Keep tests beside the behavior
they verify — infer it from path and name affinity (same directory, same
feature words); never emit a layer whose files are all or nearly all tests.
...
OUTPUT — MANDATORY FORMAT
Emit ONE fenced JSON block and nothing else ...
{
  "layers": [
    {
      "title": "string, 3-6 words, user-facing capability in domain language",
      "description": "string, 1-2 past-tense sentences enumerating what was added or updated",
      "files": [ { "id": "file-1" } ]
    }
  ],
  "summary": "One sentence enumerating the major areas added or updated."
}
```

The model returns IDs only — this is the entire output for the example:

```json
{
  "layers": [
    {
      "title": "Share videos with permanent links",
      "description": "Added watch pages with link copying and coverage.",
      "files": [{"id": "file-1"}, {"id": "file-2"}, {"id": "file-3"}]
    },
    {
      "title": "Additional changes",
      "description": "Updated web dependencies.",
      "files": [{"id": "file-4"}]
    }
  ],
  "summary": "Added permanent video links with tests plus a dependency bump."
}
```

Go validates (`internal/layergen/validate.go:78` — duplicates, unknown IDs,
omissions all fail) and hydrates every deterministic field
(`internal/layergen/validate.go:427`): layer IDs in order, per-file
`path/status/added/deleted` from the manifest, totals, generated/lockfile
hints. The model never emits a count, so counts can never mismatch.

## Two Go repairs that used to cost full re-runs

The model still makes two characteristic mistakes, and both are now fixed in
microseconds instead of minutes.

Dropped files (`internal/layergen/validate.go:109`): one omission in ~359
files used to fail the pass. Now the missing ID is placed in `Additional
changes`:

```go
for _, mf := range missing {
    g.Layers[idx].Files = append(g.Layers[idx].Files, GroupingFile{ID: mf.ID})
    placed = append(placed, mf.ID)
}
```

Test-only buckets (`internal/layergen/validate.go:159`): every
`e2e/*.spec.ts` looks alike to the model, so specs collapse into one
"Testing" layer. Go moves each test to its behavior layer by directory and
name affinity (colocated `foo.test.ts` beside `foo.ts` wins), moves only —
never copies — so exactly-once membership holds:

```go
if dst := bestBehaviorLayer(g.Layers, i, p, byID); dst >= 0 && dst != i {
    moves = append(moves, move{file: f, from: i, to: dst})
}
```

## Why large diffs stopped producing prose

The old failure mode for branch-wide diffs: megabytes in, English paragraph
out, no JSON. `boundDiff` (`internal/layergen/bounded.go:35`) caps the
model-facing diff at 512 KiB total / 64 KiB per file, cuts at line
boundaries, and marks each elision:

```go
fmt.Fprintf(&b, "[letsreview] context budget: %s truncated — first %d of %d bytes shown; manifest.json holds the full file metadata\n",
    path, len(kept), len(sec))
```

Layering is fully immune because it never reads the diff — it groups the
file index. Input size is O(files), not O(diff bytes).

## What we gave up

Per-file summaries are gone; the layer title/description/summary carries the
prose. `backfillMissingFiles` can park a genuinely ambiguous file in
`Additional changes` (coverage over precision). Over-budget hunks stay
elided for security/review with explicit markers. All three are deliberate:
each trades a little expressiveness for removing a whole model call.

## Model note: speed is not the same as obedience

Operator-reported, same large review: `gpt-6-luna` also lands around 1.5
minutes on layering, but it hallucinates grouping structure — most visibly,
it violates the "each changed file belongs to exactly one layer" rule
(`internal/layergen/prompts/layering.txt`), emitting the same file in two
layers or inventing membership `ValidateGrouping`
(`internal/layergen/validate.go:78`) then rejects. So the wall clock looks
comparable while the pass outcome is not: `gemini-3.8-flash-low` returns
usable grouping, `gpt-6-luna` returns a validation failure. This is why the
pipeline stays on the fast low-reasoning model for layering and enforces
exactly-once membership in Go rather than trusting the model.

One more operator-reported data point on that review: `gpt-6-sol` with low
effort did layering in ~1 minute with good results, and the rest of the
pipeline — review plus security analysis — took about 1.5 minutes after
that. So end to end that configuration lands around 2.5 minutes with layers
usable early.

The GLM 5.3 family was slower on the same task: GLM 5.3 flash still exceeded
3 minutes, GLM 5.3 flashx came in around 2 minutes, and GLM 5.3 also took
more than 3 minutes for layering. Same prompt, same file index — the gap is
model latency on this grouping shape, not input size.

Muse Spark 1.3 Contributor (via OpenCode) was the pleasant surprise:
operator-reported layering in ~1 minute and review in ~30 seconds, around
~2 minutes with the minimal variant — and its low-effort setting stayed
impressive rather than falling apart.

## Reproduce it

```sh
GOCACHE=/private/tmp/letsreview-gocache go test ./internal/layergen/...
```

Covers `BuildManifest`, strict grouping decode/validation, backfill and test
attachment (`grouping_test.go`), and `boundDiff` (`bounded_test.go`).
Per-pass time is in `PassState.DurationMs`; compare the `layers` pass on the
same `--diff-file` with the same harness/model. Prompt history:
`git show e020b57:internal/layergen/prompts/layering.txt`,
`git show f9917c0:internal/layergen/prompts/layering.txt`.

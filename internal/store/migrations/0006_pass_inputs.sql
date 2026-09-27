-- Per-invocation input inspector (QALAMIO-65): every harness invocation's
-- full inputs — prompt, command line, working dir, staged payload files —
-- keyed by the pipeline_runs row, pass, and a 1-based invocation index
-- (retry attempts continue the sequence; a re-run replaces its row, the
-- same way AppendPassLog overwrites a pass's log). run_row_id →
-- pipeline_runs(id) so retention/prune deletes inputs with their run.
CREATE TABLE pipeline_pass_inputs (
  run_row_id  INTEGER NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
  pass        TEXT NOT NULL,
  invocation  INTEGER NOT NULL,
  prompt      TEXT NOT NULL,
  bin         TEXT NOT NULL DEFAULT '',
  args        TEXT NOT NULL DEFAULT '[]',
  dir         TEXT NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
  PRIMARY KEY (run_row_id, pass, invocation)
);

-- Payload file metadata. Content lives deduped per run in
-- pipeline_input_blobs (sha256 key): the same diff rides review.diff and
-- security.diff, and a retry restages byte-identical payloads.
CREATE TABLE pipeline_pass_input_files (
  run_row_id  INTEGER NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
  pass        TEXT NOT NULL,
  invocation  INTEGER NOT NULL,
  name        TEXT NOT NULL,
  size        INTEGER NOT NULL,
  truncated   INTEGER NOT NULL DEFAULT 0,
  sha256      TEXT NOT NULL,
  PRIMARY KEY (run_row_id, pass, invocation, name)
);

-- Deduped payload content, one row per (run, content hash).
CREATE TABLE pipeline_input_blobs (
  run_row_id  INTEGER NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
  sha256      TEXT NOT NULL,
  content     TEXT NOT NULL,
  PRIMARY KEY (run_row_id, sha256)
);

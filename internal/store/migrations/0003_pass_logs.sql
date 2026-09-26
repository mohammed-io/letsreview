-- CI-style per-pass agent logs (QALAMIO-52): every harness invocation's
-- stdout lands here, keyed by the pipeline_runs row and pass. One row per
-- (run, pass); AppendPassLog appends and keeps the trailing
-- MaxRawOutputBytes (the JSON the passes emit sits at the tail).
-- run_row_id → pipeline_runs(id) so retention/prune deletes logs with
-- their run.
CREATE TABLE pipeline_pass_logs (
  run_row_id INTEGER NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
  pass       TEXT NOT NULL,
  log        TEXT NOT NULL,
  truncated  INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL DEFAULT (unixepoch()),
  PRIMARY KEY (run_row_id, pass)
);

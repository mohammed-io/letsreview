-- Run content (QALAMIO-54): the validated pass artifacts live in the DB —
-- the four JSON files (layers/security/review/findings-output.json) are no
-- longer written or served. One row per (run, kind): "layers" is the merged
-- described layers JSON (grouping + summaries prose), "findings" is the
-- merged security + review + diagrams JSON. run_row_id → pipeline_runs(id)
-- so retention/prune deletes content with its run.
CREATE TABLE pipeline_artifacts (
  run_row_id INTEGER NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
  kind       TEXT NOT NULL CHECK (kind IN ('layers','findings')),
  json       TEXT NOT NULL,
  updated_at INTEGER NOT NULL DEFAULT (unixepoch()),
  PRIMARY KEY (run_row_id, kind)
);
CREATE INDEX idx_pipeline_artifacts_project ON pipeline_artifacts(run_row_id);

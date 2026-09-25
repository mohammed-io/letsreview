CREATE TABLE projects (
  id          TEXT PRIMARY KEY,            -- md5 hex of abs repo path (unchanged)
  path        TEXT NOT NULL UNIQUE,
  state       TEXT NOT NULL DEFAULT 'active'
              CHECK (state IN ('active','stale','pinned')),
  created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
  last_ping   INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE branches (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id   TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name         TEXT NOT NULL,
  created_at   INTEGER NOT NULL DEFAULT (unixepoch()),
  last_seen_at INTEGER NOT NULL DEFAULT (unixepoch()),
  UNIQUE (project_id, name)
);

CREATE TABLE pipeline_runs (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id        TEXT NOT NULL UNIQUE,      -- 8-byte hex from layergen RunSnapshot
  project_id    TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  branch_id     INTEGER NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
  state         TEXT NOT NULL DEFAULT 'running'
                CHECK (state IN ('running','ready','errored','successful')),
  error_message TEXT NOT NULL DEFAULT '',
  raw_output    TEXT NOT NULL DEFAULT '',  -- bounded harness stdout capture
  pid           INTEGER NOT NULL DEFAULT 0, -- live process-group leader; 0 when terminal
  diff_hash     TEXT NOT NULL DEFAULT '',
  base_ref      TEXT NOT NULL DEFAULT '',
  passes        TEXT NOT NULL DEFAULT '[]', -- JSON []PassState
  created_at    INTEGER NOT NULL DEFAULT (unixepoch()),
  started_at    INTEGER,
  errored_at    INTEGER,
  success_at    INTEGER
);
CREATE INDEX idx_pipeline_runs_project ON pipeline_runs(project_id, created_at DESC);
CREATE INDEX idx_pipeline_runs_branch ON pipeline_runs(branch_id, created_at DESC);

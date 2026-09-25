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

CREATE TABLE sessions (
  id         TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  branch_id  INTEGER NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
  title      TEXT NOT NULL DEFAULT '',
  mode       TEXT NOT NULL DEFAULT 'working',  -- working|staged|refs
  base_ref   TEXT NOT NULL DEFAULT '',
  head_ref   TEXT NOT NULL DEFAULT '',
  diff       TEXT NOT NULL DEFAULT '',         -- raw unified diff (gitdiff Request.Raw())
  summary    TEXT NOT NULL DEFAULT '',
  stats      TEXT NOT NULL DEFAULT '{}',       -- JSON map[string]int
  meta       TEXT NOT NULL DEFAULT '{}',       -- JSON map[string]string
  created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE summaries (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  pipeline_run_id INTEGER NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
  project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  file_name       TEXT NOT NULL,
  from_line       INTEGER NOT NULL,
  to_line         INTEGER NOT NULL,
  severity        TEXT NOT NULL DEFAULT 'info'
                  CHECK (severity IN ('info','trivial','minor','major','critical')),
  text            TEXT NOT NULL,
  kind            TEXT NOT NULL DEFAULT 'hunk' CHECK (kind IN ('file','hunk','overview')),
  created_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX idx_summaries_run    ON summaries(pipeline_run_id);
CREATE INDEX idx_summaries_anchor ON summaries(project_id, file_name, from_line);

CREATE TABLE comments (
  id              TEXT PRIMARY KEY,
  session_id      TEXT REFERENCES sessions(id) ON DELETE SET NULL,  -- history survives branch/session cleanup
  branch_id       INTEGER REFERENCES branches(id) ON DELETE SET NULL,
  branch_name     TEXT NOT NULL DEFAULT '',                          -- snapshot for history display
  pipeline_run_id INTEGER REFERENCES pipeline_runs(id) ON DELETE SET NULL,
  project_id      TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  file_name       TEXT NOT NULL,
  from_line       INTEGER NOT NULL,
  to_line         INTEGER NOT NULL,
  body            TEXT NOT NULL,
  source          TEXT NOT NULL DEFAULT 'human' CHECK (source IN ('human','agent')),
  created_at      INTEGER NOT NULL DEFAULT (unixepoch()),
  resolved        INTEGER NOT NULL DEFAULT 0,
  resolved_at     INTEGER,
  sent_at         INTEGER                                  -- set when the comment was sent to the review agent
);
CREATE INDEX idx_comments_session   ON comments(session_id, created_at);
CREATE INDEX idx_comments_unresolved ON comments(project_id, resolved) WHERE resolved = 0;
CREATE INDEX idx_comments_sent ON comments(session_id, sent_at) WHERE sent_at IS NOT NULL;

CREATE TABLE explanations (
  id         TEXT PRIMARY KEY,
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  file_name  TEXT NOT NULL,
  from_line  INTEGER NOT NULL,
  to_line    INTEGER NOT NULL,
  body       TEXT NOT NULL,
  created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE explanation_requests (
  id         TEXT PRIMARY KEY,
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  file_name  TEXT NOT NULL,
  from_line  INTEGER NOT NULL,
  to_line    INTEGER NOT NULL,
  resolved   INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE events (
  seq        INTEGER PRIMARY KEY AUTOINCREMENT, -- global, replaces nextEventSeq
  type       TEXT NOT NULL,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  payload    TEXT NOT NULL,                     -- JSON review|explanation_request|explanation
  created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX idx_events_project ON events(project_id, seq);

-- §3 diagrams: sequence diagrams produced by the diagrams pass, one row set
-- per (pipeline run, layer). Wire shape lives in the server adapter; these
-- rows hold the pure JSON data (no mermaid/SVG).
CREATE TABLE diagrams (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  pipeline_run_id INTEGER NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
  layer_id        INTEGER NOT NULL,          -- layer id from the layers pass
  title           TEXT NOT NULL,
  sort_order      INTEGER NOT NULL DEFAULT 0,
  created_at      INTEGER NOT NULL DEFAULT (unixepoch()),
  UNIQUE (pipeline_run_id, layer_id, sort_order)
);

CREATE TABLE diagram_participants (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  diagram_id INTEGER NOT NULL REFERENCES diagrams(id) ON DELETE CASCADE,
  name       TEXT NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  UNIQUE (diagram_id, sort_order)
);

CREATE TABLE diagram_messages (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  diagram_id INTEGER NOT NULL REFERENCES diagrams(id) ON DELETE CASCADE,
  from_idx   INTEGER NOT NULL,
  to_idx     INTEGER NOT NULL,
  label      TEXT NOT NULL,
  self       INTEGER NOT NULL DEFAULT 0,
  sort_order INTEGER NOT NULL DEFAULT 0,
  CHECK (from_idx >= 0 AND to_idx >= 0),
  UNIQUE (diagram_id, sort_order)
);

-- §4 meta: small key/value table for one-time guards and markers, e.g. the
-- per-project legacy-import guard ("imported_v1:<projectID>").
CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

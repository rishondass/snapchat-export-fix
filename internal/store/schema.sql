PRAGMA journal_mode = WAL;

CREATE TABLE IF NOT EXISTS jobs (
    id          INTEGER PRIMARY KEY,
    created_at  INTEGER NOT NULL,
    state       TEXT    NOT NULL, -- created|planning|ready|running|paused|cancelled|done|failed
    config_json TEXT    NOT NULL,
    plan_json   TEXT,             -- scan report summary shown in the UI
    error       TEXT
);

CREATE TABLE IF NOT EXISTS job_sources (
    job_id      INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    path        TEXT    NOT NULL,
    fingerprint TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_job_sources ON job_sources(job_id);

-- Work units are identified by a deterministic key (content-derived), so a
-- resumed job's re-planned units line up with their stored states and
-- finished work is never repeated.
CREATE TABLE IF NOT EXISTS work_units (
    id           INTEGER PRIMARY KEY,
    job_id       INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    unit_key     TEXT    NOT NULL,
    kind         TEXT    NOT NULL, -- single|group
    subject      TEXT    NOT NULL, -- main member path (first segment for groups)
    state        TEXT    NOT NULL, -- pending|running|done|failed|skipped
    attempts     INTEGER NOT NULL DEFAULT 0,
    error        TEXT,
    outputs_json TEXT,
    updated_at   INTEGER NOT NULL,
    UNIQUE (job_id, unit_key)
);
CREATE INDEX IF NOT EXISTS idx_units_job_state ON work_units(job_id, state);

CREATE TABLE IF NOT EXISTS warnings (
    id         INTEGER PRIMARY KEY,
    job_id     INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    unit_id    INTEGER,
    code       TEXT    NOT NULL,
    severity   INTEGER NOT NULL,
    subject    TEXT,
    message    TEXT    NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_warnings_job ON warnings(job_id, severity, code);

CREATE TABLE IF NOT EXISTS settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

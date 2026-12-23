CREATE TABLE queries (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    started_at_ms INTEGER NOT NULL,
    target        TEXT    NOT NULL,
    database_name TEXT    NOT NULL,
    user_name     TEXT    NOT NULL,
    source        TEXT    NOT NULL CHECK (source IN ('claude', 'user')),
    fingerprint   TEXT    NOT NULL,
    kind          TEXT    NOT NULL CHECK (kind IN ('query', 'explain', 'analyze')),
    sql_text      TEXT    NOT NULL,
    keeps_values  INTEGER NOT NULL,
    read_only     INTEGER NOT NULL,
    is_catalog    INTEGER NOT NULL,
    duration_ms   REAL    NOT NULL,
    execution_ms  REAL,
    row_count     INTEGER,
    plan          TEXT    NOT NULL,
    error_code    TEXT    NOT NULL,
    error_message TEXT    NOT NULL,
    note          TEXT    NOT NULL
);

CREATE INDEX queries_same_query ON queries (fingerprint, target, database_name, id);

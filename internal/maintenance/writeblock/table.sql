CREATE TABLE IF NOT EXISTS kvs
(
    key        TEXT NOT NULL PRIMARY KEY,
    value      BLOB NOT NULL,
    version    INT  NOT NULL,
    expires_at TEXT
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS vectors
(
    path   TEXT NOT NULL,
    key    TEXT NOT NULL,
    vector BLOB NOT NULL,
    PRIMARY KEY (path, key)
);

CREATE INDEX IF NOT EXISTS vectors_key ON vectors (key);

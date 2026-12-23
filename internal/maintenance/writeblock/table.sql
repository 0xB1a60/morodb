CREATE TABLE IF NOT EXISTS kvs
(
    key         TEXT NOT NULL PRIMARY KEY,
    value       BLOB NOT NULL,
    version     INT  NOT NULL,
    compression INT  NOT NULL,
    expires_at  TEXT
) WITHOUT ROWID

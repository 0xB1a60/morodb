CREATE TABLE IF NOT EXISTS kvs
(
    keyspace    TEXT    NOT NULL,
    key         TEXT    NOT NULL,
    value       BLOB,
    is_deleted  BOOLEAN NOT NULL,
    version     INT     NOT NULL,
    compression INT     NOT NULL,
    expires_at  TEXT,
    metadata    BLOB,
    PRIMARY KEY (keyspace, key)
)
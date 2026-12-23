CREATE TABLE IF NOT EXISTS kvs
(
    keyspace    TEXT    NOT NULL,
    key         TEXT    NOT NULL,
    value       BLOB,
    is_deleted  BOOLEAN NOT NULL,
    version     INT     NOT NULL,
    compression INT     NOT NULL,
    expires_at  TEXT,
    metadata    BLOB
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_kvs_keyspace_key_version ON kvs (keyspace, key, version DESC)
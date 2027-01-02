CREATE TABLE IF NOT EXISTS vectors
(
    keyspace TEXT NOT NULL,
    key      TEXT NOT NULL,
    version  INT  NOT NULL,
    path     TEXT NOT NULL,
    vector   BLOB NOT NULL,
    PRIMARY KEY (keyspace, key, version, path)
)

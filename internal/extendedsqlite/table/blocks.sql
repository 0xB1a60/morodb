CREATE TABLE IF NOT EXISTS blocks
(
    keyspace       TEXT    NOT NULL,
    name           TEXT    NOT NULL,
    keyspace_path  TEXT    NOT NULL,
    checksum       TEXT    NOT NULL,
    index_checksum TEXT,
    count          INTEGER NOT NULL,
    expiring_count INTEGER NOT NULL,
    low            TEXT    NOT NULL,
    high           TEXT    NOT NULL,
    PRIMARY KEY (keyspace, name)
)
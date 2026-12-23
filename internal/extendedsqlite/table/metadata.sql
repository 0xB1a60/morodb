CREATE TABLE IF NOT EXISTS metadata
(
    field   TEXT PRIMARY KEY,
    version INT NOT NULL,
    value   TEXT
);
INSERT OR IGNORE INTO metadata (field, version, value)
VALUES ('version', 0, 0);
INSERT OR IGNORE INTO metadata (field, version, value)
VALUES ('block_version', 0, 0);
INSERT OR IGNORE INTO metadata (field, version, value)
VALUES ('_loading', 0, false);
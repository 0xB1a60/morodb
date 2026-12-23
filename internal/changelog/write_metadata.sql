CREATE TABLE IF NOT EXISTS metadata
(
    field   TEXT PRIMARY KEY,
    version INT NOT NULL,
    value   TEXT
);

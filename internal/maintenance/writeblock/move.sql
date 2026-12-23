ATTACH '%s' AS dist;
ATTACH '%s' AS old;

BEGIN TRANSACTION;

-- Capture the matching keys once
CREATE TEMP TABLE keys_to_move AS
SELECT old.kvs.key AS key
FROM dist.future_distribution AS fd
JOIN old.kvs ON old.kvs.key = fd.key
WHERE fd.old_location = ?
 AND fd.new_location = ?;

-- Insert those rows into the destination table
INSERT INTO kvs (key, value, compression, version, expires_at)
SELECT old.kvs.key, old.kvs.value, old.kvs.compression, old.kvs.version, old.kvs.expires_at
FROM old.kvs
JOIN keys_to_move ON keys_to_move.key = old.kvs.key;

-- Delete the same rows from the source
DELETE FROM old.kvs
WHERE key IN (SELECT key FROM keys_to_move);

DROP TABLE keys_to_move;

COMMIT;

DETACH DATABASE dist;
DETACH DATABASE old;

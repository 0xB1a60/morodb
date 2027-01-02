ATTACH '%s' AS dist;
ATTACH '%s' AS old;

BEGIN TRANSACTION;

-- Capture the matching keys once
CREATE TEMP TABLE keys_to_move AS
SELECT old.kvs.key AS key
FROM dist.future_distribution AS fd
JOIN old.kvs ON old.kvs.key = fd.key
WHERE fd.old_location = ?1
 AND fd.new_location = ?2;

-- Insert those rows into the destination table
INSERT INTO kvs (key, value, version, expires_at)
SELECT old.kvs.key, old.kvs.value, old.kvs.version, old.kvs.expires_at
FROM old.kvs
JOIN keys_to_move ON keys_to_move.key = old.kvs.key;

INSERT INTO vectors (path, key, vector)
SELECT old.vectors.path, old.vectors.key, old.vectors.vector
FROM old.vectors
JOIN keys_to_move ON keys_to_move.key = old.vectors.key;

-- Delete the same rows from the source
DELETE FROM old.vectors
WHERE key IN (SELECT key FROM keys_to_move);

DELETE FROM old.kvs
WHERE key IN (SELECT key FROM keys_to_move);

DROP TABLE keys_to_move;

COMMIT;

DETACH DATABASE dist;
DETACH DATABASE old;

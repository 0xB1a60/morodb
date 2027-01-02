----------------------------------------------------------
-- 1. DELETE FROM main.kvs only where key exists in main
--    Collect affected keys first
----------------------------------------------------------

CREATE TEMP TABLE to_delete AS
SELECT key
FROM other.kvs
WHERE is_deleted = 1
  AND keyspace = ?
  AND key IN (SELECT key FROM main.kvs);

-- Perform the delete
DELETE
FROM main.vectors
WHERE key IN (SELECT key FROM to_delete);

DELETE
FROM main.kvs
WHERE key IN (SELECT key FROM to_delete);

-- Remove only those rows from other.kvs
DELETE
FROM other.kvs
WHERE keyspace = ?
  AND key IN (SELECT key FROM to_delete);

DROP TABLE to_delete;


----------------------------------------------------------
-- 2. INSERT OR REPLACE (UPSERT)
--    Collect affected keys first
----------------------------------------------------------

CREATE TEMP TABLE to_upsert AS
SELECT key
FROM other.kvs
WHERE is_deleted = 0
  AND keyspace = ?
  AND key IN (SELECT key FROM main.kvs);

-- The new version replaces all vectors of the old one
DELETE
FROM main.vectors
WHERE key IN (SELECT key FROM to_upsert);

INSERT INTO main.vectors (path, key, vector)
SELECT path, key, vector
FROM other.vectors
WHERE keyspace = ?
  AND key IN (SELECT key FROM to_upsert);

-- Perform the insert/upsert
INSERT OR
REPLACE INTO main.kvs (key, value, version, expires_at)
SELECT key, value, version, expires_at
FROM other.kvs
WHERE keyspace = ?
  AND key IN (SELECT key FROM to_upsert);

-- Remove only rows we actually inserted/upserted
DELETE
FROM other.vectors
WHERE keyspace = ?
  AND key IN (SELECT key FROM to_upsert);

DELETE
FROM other.kvs
WHERE keyspace = ?
  AND key IN (SELECT key FROM to_upsert);

DROP TABLE to_upsert;
-- The merge log has only vectors of documents that are not deleted

DELETE
FROM main.vectors
WHERE key IN (SELECT key
              FROM other.kvs
              WHERE keyspace = ?);

INSERT INTO main.vectors (path, key, vector)
SELECT path, key, vector
FROM other.vectors
WHERE keyspace = ?;

DELETE
FROM other.vectors
WHERE keyspace = ?;

DELETE
FROM main.kvs
WHERE key IN (SELECT key
              FROM other.kvs
              WHERE is_deleted = 1 AND keyspace = ?);

INSERT OR
REPLACE INTO main.kvs (key, value, version, expires_at)
SELECT key, value, version, expires_at
FROM other.kvs
WHERE is_deleted = 0
  AND keyspace = ?;

-- Remove rows from other that were inserted/replaced
DELETE
FROM other.kvs
WHERE is_deleted = 0
  AND keyspace = ?
  AND EXISTS (SELECT 1
              FROM main.kvs
              WHERE key = other.kvs.key
                AND keyspace = other.kvs.keyspace);

SELECT keyspace,
       MAX(is_deleted)                             AS is_deleted,
       SUM(CASE WHEN is_deleted THEN 1 ELSE 0 END) AS deleted_count,
       MAX(expires_at IS NOT NULL)                 AS has_expiring
FROM kvs
WHERE version > ?1 AND version <= ?2
GROUP BY keyspace
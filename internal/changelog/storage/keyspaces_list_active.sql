SELECT keyspace,
       MAX(expires_at IS NOT NULL) AS has_expiring
FROM (SELECT keyspace, MAX(version), is_deleted, expires_at
      FROM kvs
      WHERE version > ?1 AND version <= ?2
      GROUP BY keyspace, key)
WHERE is_deleted = 0
GROUP BY keyspace
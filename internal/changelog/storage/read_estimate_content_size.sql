SELECT COALESCE(SUM(
                        CASE
                            WHEN row_size = 0 THEN 100
                            ELSE CAST(ROUND(row_size * 1.1) AS INTEGER)
                            END
                ), 0) AS approx_bytes
FROM (SELECT OCTET_LENGTH(key)
                 + OCTET_LENGTH(keyspace)
                 + COALESCE(LENGTH(value), 0) AS row_size
      FROM kvs
      WHERE version BETWEEN ?1 AND ?2
      UNION ALL
      SELECT OCTET_LENGTH(key)
                 + OCTET_LENGTH(keyspace)
                 + OCTET_LENGTH(path)
                 + OCTET_LENGTH(vector) AS row_size
      FROM vectors
      WHERE version BETWEEN ?1 AND ?2)

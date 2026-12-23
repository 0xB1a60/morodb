SELECT EXISTS (SELECT 1
               FROM (SELECT MAX(version), is_deleted
                     FROM kvs
                     WHERE keyspace = ?
                     GROUP BY key)
               WHERE is_deleted = 0) AS has_live_key;

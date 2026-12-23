DELETE
FROM kvs
WHERE rowid NOT IN (SELECT rowid
                    FROM (SELECT rowid, MAX(version)
                          FROM kvs
                          GROUP BY keyspace, key));

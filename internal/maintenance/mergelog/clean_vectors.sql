-- the table of the kvs has only the newest version of every key, and a deleted or expired one has no vectors
DELETE
FROM vectors
WHERE NOT EXISTS (SELECT 1
                  FROM kvs
                  WHERE kvs.keyspace = vectors.keyspace
                    AND kvs.key = vectors.key
                    AND kvs.version = vectors.version
                    AND kvs.is_deleted = 0);

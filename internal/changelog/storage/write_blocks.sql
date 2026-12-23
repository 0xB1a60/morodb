DELETE
FROM main.blocks
WHERE EXISTS (SELECT 1
              FROM main.metadata m
                       JOIN other.metadata o ON o.field = m.field
              WHERE m.field = 'block_version'
                AND CAST(o.value AS INTEGER) > CAST(m.value AS INTEGER));

INSERT INTO main.blocks(keyspace, name, keyspace_path, checksum, index_checksum, count, expiring_count, low, high)
SELECT keyspace, name, keyspace_path, checksum, index_checksum, count, expiring_count, low, high
FROM other.blocks
WHERE EXISTS (SELECT 1
              FROM main.metadata m
                       JOIN other.metadata o ON o.field = m.field
              WHERE m.field = 'block_version'
                AND CAST(o.value AS INTEGER) > CAST(m.value AS INTEGER));
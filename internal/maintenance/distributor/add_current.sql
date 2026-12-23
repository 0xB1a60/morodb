INSERT INTO current_distribution (key, size, location)
SELECT key,
       (LENGTH(CAST(key AS BLOB)) + LENGTH(value)) + 16 AS size,
       ?                                                AS location
FROM other.kvs;
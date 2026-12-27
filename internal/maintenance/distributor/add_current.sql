-- octet_length of a stored column does not read its content.
-- The version is stored after the value, so it is only read for the rows without overflow pages,
-- otherwise all pages of the value would be read to get to it
INSERT INTO current_distribution (key, value_size, version, expires_at_size, location)
SELECT key,
       octet_length(value),
       CASE WHEN octet_length(key) + octet_length(value) <= %d THEN version END,
       ifnull(octet_length(expires_at), 0),
       ?
FROM other.kvs;

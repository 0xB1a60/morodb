INSERT INTO future_distribution (key, size, old_location, new_location)
WITH cumulative AS (SELECT key,
                           size,
                           location                                                                 AS old_location,
                           SUM(size)
                               OVER (ORDER BY key ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW) AS running_total
                    FROM current_distribution)
SELECT key,
       size,
       old_location,
       -- integer division floors, as running_total - size is never negative
       (running_total - size) / %d + 1 AS new_location
FROM cumulative
ORDER BY key;
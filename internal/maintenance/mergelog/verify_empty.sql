SELECT EXISTS (SELECT 1
               FROM kvs
               WHERE kvs.is_deleted = 0)
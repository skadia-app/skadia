-- The runner of the tasks and the import of the map data measure how large the
-- database grows. The server answers only a role that may connect, and no
-- purpose has that right.
CREATE FUNCTION skadia_task.database_size() RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT pg_database_size(current_database())
$$;
REVOKE ALL ON FUNCTION skadia_task.database_size() FROM PUBLIC;
INSERT INTO skadia_rules.routine VALUES ('skadia_task.database_size()', '{jobs,maps}');

-- Configuration and policy changes can each commit independently.
CREATE FUNCTION skadia_task.configure_activity_streams(step text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,public,pg_temp AS $$
BEGIN
    CASE step
    WHEN 'configure' THEN
        ALTER TABLE activity_streams SET (
            timescaledb.compress,
            timescaledb.compress_segmentby = 'activity_id',
            timescaledb.compress_orderby = 'time DESC'
        );
    WHEN 'schedule' THEN
        PERFORM add_compression_policy('activity_streams', INTERVAL '7 days', if_not_exists=>true);
    WHEN 'remove' THEN
        PERFORM remove_compression_policy('activity_streams', if_exists=>true);
    ELSE
        RAISE invalid_parameter_value;
    END CASE;
END
$$;
REVOKE ALL ON FUNCTION skadia_task.configure_activity_streams(text) FROM PUBLIC;
INSERT INTO skadia_rules.routine VALUES ('skadia_task.configure_activity_streams(text)','{admin}');

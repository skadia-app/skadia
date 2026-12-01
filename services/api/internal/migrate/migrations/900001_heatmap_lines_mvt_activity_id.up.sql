DO $$
DECLARE
    fn TEXT;
    patched TEXT;
BEGIN
    SELECT pg_get_functiondef('heatmap_lines_mvt(integer,integer,integer,json)'::regprocedure) INTO fn;

    IF position('hl.activity_id::text AS activity_id' in fn) > 0 THEN
        RETURN;
    END IF;

    patched := replace(
        fn,
        E'hl.id,\n            hl.sport_type,',
        E'hl.id,\n            hl.activity_id::text AS activity_id,\n            hl.sport_type,'
    );

    IF patched = fn THEN
        RAISE EXCEPTION 'heatmap_lines_mvt_activity_id migration could not patch heatmap_lines_mvt SELECT list';
    END IF;

    EXECUTE patched;
END $$;

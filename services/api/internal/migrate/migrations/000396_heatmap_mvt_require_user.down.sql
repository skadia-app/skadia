-- Restore the previous user_id handling of the heatmap function sources: a
-- missing user_id means no user filter. Patched through pg_get_functiondef,
-- which keeps SECURITY DEFINER, the pinned search_path and the grants.
DO $$
DECLARE
    spec    RECORD;
    fn      TEXT;
    patched TEXT;
BEGIN
    FOR spec IN
        SELECT * FROM (VALUES
            ('heatmap_lines_mvt(integer,integer,integer,json)',  'user_filter         := ', 'hl'),
            ('heatmap_points_mvt(integer,integer,integer,json)', 'user_filter     := ',     'hp')
        ) AS s(signature, assign_prefix, alias)
    LOOP
        fn := pg_get_functiondef(spec.signature::regprocedure);
        IF position('Per-user source requires user_id' IN fn) = 0 THEN
            CONTINUE;
        END IF;

        patched := replace(
            fn,
            $new$user_filter := CASE
        WHEN TRIM(query_params->>'user_id') ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
        THEN TRIM(query_params->>'user_id')::UUID
    END;
    -- Per-user source requires user_id: a missing or malformed id yields an
    -- empty tile, never the data of all users.
    IF user_filter IS NULL THEN
        RETURN ''::BYTEA;
    END IF;$new$,
            spec.assign_prefix || $old$NULLIF(TRIM(query_params->>'user_id'), '')::UUID;$old$
        );
        IF patched = fn THEN
            RAISE EXCEPTION 'heatmap_mvt_require_user down migration could not restore the user_id assignment of %', spec.signature;
        END IF;

        fn := patched;
        patched := replace(
            fn,
            'AND ' || spec.alias || '.user_id = user_filter',
            'AND (user_filter      IS NULL OR ' || spec.alias || '.user_id = user_filter)'
        );
        IF patched = fn THEN
            RAISE EXCEPTION 'heatmap_mvt_require_user down migration could not restore the user filter of %', spec.signature;
        END IF;

        EXECUTE patched;
    END LOOP;
END $$;

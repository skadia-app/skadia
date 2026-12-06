-- The heatmap function sources are per-user tiles. They used to treat a
-- missing user_id as "no filter" and returned the heatmap of every user, and
-- a malformed user_id raised a cast error. The API tile proxy always sends the
-- caller's id, so legitimate requests are unaffected; a request that reaches
-- the tile server without a valid user_id now gets an empty tile instead of
-- all users' data.
--
-- The functions are patched through pg_get_functiondef, which keeps
-- SECURITY DEFINER, the pinned search_path and the EXECUTE grants of the
-- tile-server-role migration. Re-running this migration is a no-op.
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
        IF position('Per-user source requires user_id' IN fn) > 0 THEN
            CONTINUE;
        END IF;

        patched := replace(
            fn,
            spec.assign_prefix || $old$NULLIF(TRIM(query_params->>'user_id'), '')::UUID;$old$,
            $new$user_filter := CASE
        WHEN TRIM(query_params->>'user_id') ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
        THEN TRIM(query_params->>'user_id')::UUID
    END;
    -- Per-user source requires user_id: a missing or malformed id yields an
    -- empty tile, never the data of all users.
    IF user_filter IS NULL THEN
        RETURN ''::BYTEA;
    END IF;$new$
        );
        IF patched = fn THEN
            RAISE EXCEPTION 'heatmap_mvt_require_user migration could not patch the user_id assignment of %', spec.signature;
        END IF;

        fn := patched;
        patched := replace(
            fn,
            'AND (user_filter      IS NULL OR ' || spec.alias || '.user_id = user_filter)',
            'AND ' || spec.alias || '.user_id = user_filter'
        );
        IF patched = fn THEN
            RAISE EXCEPTION 'heatmap_mvt_require_user migration could not patch the user filter of %', spec.signature;
        END IF;

        EXECUTE patched;
    END LOOP;
END $$;

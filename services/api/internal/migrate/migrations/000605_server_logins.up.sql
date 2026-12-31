-- The functions of the rules look up a name in their own schema first and
-- among the temporary objects of a session last.
DO $$
DECLARE f regprocedure; revised text; known constant text := 'pg_catalog,public,skadia_rules,pg_temp';
BEGIN
    FOR f IN SELECT oid FROM pg_proc WHERE pronamespace='skadia_rules'::regnamespace
            AND proconfig @> ARRAY['search_path=pg_catalog, public, skadia_rules, pg_temp'] LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path=pg_catalog,skadia_rules,public,pg_temp',f);
    END LOOP;
    revised := pg_get_functiondef('skadia_rules.extras()'::regprocedure);
    IF strpos(revised,known)=0 THEN
        RAISE EXCEPTION 'Unexpected definition of skadia_rules.extras()';
    END IF;
    EXECUTE replace(revised,known,'pg_catalog,skadia_rules,public,pg_temp');
END
$$;
ALTER FUNCTION public.skadia_lift_osm_metadata(bigint) SET search_path=pg_catalog,pg_temp;

ALTER FUNCTION public.skadia_lift_osm_metadata(bigint) SET search_path=pg_catalog;
DO $$
DECLARE f regprocedure;
BEGIN
    EXECUTE replace(pg_get_functiondef('skadia_rules.extras()'::regprocedure),
        'pg_catalog,skadia_rules,public,pg_temp','pg_catalog,public,skadia_rules,pg_temp');
    FOR f IN SELECT oid FROM pg_proc WHERE pronamespace='skadia_rules'::regnamespace
            AND proname NOT IN ('register_tables','install_roles','install_function_roles')
            AND proconfig @> ARRAY['search_path=pg_catalog, skadia_rules, public, pg_temp'] LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path=pg_catalog,public,skadia_rules,pg_temp',f);
    END LOOP;
END
$$;

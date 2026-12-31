CREATE TEMP TABLE unchanged ON COMMIT DROP AS
SELECT rel FROM skadia_rules.applied a JOIN skadia_rules.class c USING (rel)
WHERE CASE WHEN to_regclass(rel) IS NOT NULL THEN a.actual = skadia_rules.actual(c) END;

CREATE OR REPLACE FUNCTION skadia_rules.actual(r skadia_rules.class) RETURNS text LANGUAGE sql STABLE
SET search_path=pg_catalog,public,skadia_rules,pg_temp AS $$
    SELECT md5(string_agg(concat_ws('|',c.oid,c.relowner,c.relrowsecurity,c.relforcerowsecurity,c.relacl,c.reloptions,
        CASE WHEN c.relkind='v' THEN pg_get_viewdef(c.oid) END,
        CASE WHEN r.kind='series' THEN (SELECT string_agg(part::text,',' ORDER BY part)
             FROM partition_grants WHERE rel=r.rel) END,
        (SELECT string_agg(concat_ws(':',attname,attacl,atttypid,atttypmod),',' ORDER BY attnum)
            FROM pg_attribute WHERE attrelid=c.oid AND attnum>0 AND NOT attisdropped),
        (SELECT string_agg(concat_ws(':',seq.oid,seq.relacl),',' ORDER BY seq.oid)
            FROM owned_sequences seq WHERE seq.parent=c.oid),
        (SELECT string_agg(concat_ws(':',polname,polcmd,polroles,polpermissive,pg_get_expr(polqual,polrelid),
            pg_get_expr(polwithcheck,polrelid)),',' ORDER BY polname) FROM pg_policy WHERE polrelid=c.oid),
        (SELECT string_agg(concat_ws(':',pg_get_triggerdef(t.oid),t.tgenabled,p.proowner,p.proacl,pg_get_functiondef(p.oid)),
            ',' ORDER BY tgname) FROM pg_trigger t JOIN pg_proc p ON p.oid=t.tgfoid
            WHERE tgrelid=c.oid AND tgname IN ('skadia_account_guard','skadia_lock_only','register_import_gear_assignment','workshop_zone_revision','workshop_takeover_settled'))),';' ORDER BY c.oid))
    FROM application_relations c WHERE c.oid=r.rel::regclass OR
        (c.relnamespace IN ('skadia_account'::regnamespace,'skadia_task'::regnamespace) AND
         c.relname=r.rel) OR (cardinality(r.directory)>0 AND c.oid=to_regclass('public.skadia_accounts'))
$$;
DROP FUNCTION skadia_rules.rights(aclitem[], "char", oid);

UPDATE skadia_rules.applied a SET actual = skadia_rules.actual(c)
FROM skadia_rules.class c JOIN unchanged USING (rel) WHERE a.rel = c.rel;

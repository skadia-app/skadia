-- Materialize directories before installing views that reference them.
DO $$
DECLARE item record; original text; revised text;
BEGIN
    FOR item IN SELECT * FROM (VALUES
        ('skadia_rules.apply_rules()', 'ORDER BY c.guarded DESC,c.rel', 'ORDER BY (c.rel=''users'') DESC,c.guarded DESC,c.rel'),
        ('skadia_rules.restore()', 'ORDER BY guarded DESC,rel', 'ORDER BY (rel=''users'') DESC,guarded DESC,rel')
    ) AS rules(signature, old_order, new_order) LOOP
        original := pg_get_functiondef(item.signature::regprocedure);
        revised := replace(original,item.old_order,item.new_order);
        IF revised IS NOT DISTINCT FROM original THEN
            RAISE EXCEPTION 'Unexpected directory installation order in %',item.signature;
        END IF;
        EXECUTE revised;
    END LOOP;
END
$$;
-- Keep directory grants with the view, including after a schema change.
ALTER TABLE skadia_rules.class ADD COLUMN directory_readers text[] NOT NULL DEFAULT '{}';
UPDATE skadia_rules.class SET directory_readers='{account,tool_ro,tool_rw,request,admin,compare,upkeep,removal}' WHERE rel='users';
ALTER FUNCTION skadia_rules.account_rights(skadia_rules.class) RENAME TO account_table_rights;
CREATE FUNCTION skadia_rules.account_rights(r skadia_rules.class) RETURNS void LANGUAGE plpgsql
SET search_path=pg_catalog,skadia_rules,pg_temp AS $$
DECLARE request name := public.skadia_db_role('skadia_request'); readers text;
BEGIN
    PERFORM account_table_rights(r);
    IF cardinality(r.directory)>0 THEN
        EXECUTE 'REVOKE SELECT ON public.skadia_accounts FROM '||names();
        readers := names(r.directory_readers);
        IF readers IS NOT NULL THEN
            EXECUTE 'GRANT SELECT ON public.skadia_accounts TO '||readers;
        END IF;
        IF EXISTS (SELECT FROM pg_roles WHERE rolname=request) THEN
            EXECUTE format('REVOKE SELECT ON public.skadia_accounts FROM %I',request);
            IF 'request'=ANY(r.directory_readers) THEN
                EXECUTE format('GRANT SELECT ON public.skadia_accounts TO %I',request);
            END IF;
        END IF;
    END IF;
END
$$;
DELETE FROM skadia_rules.applied WHERE rel='users';
UPDATE skadia_rules.predicate_revision SET digest='afa02fe0f51a9785db4db1f7ed7fd94e';

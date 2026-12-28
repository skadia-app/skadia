-- Materialize directories before installing views that reference them.
DO $$
DECLARE item record; original text; revised text;
BEGIN
    FOR item IN SELECT * FROM (VALUES
        ('skadia_rules.apply_rules()', 'ORDER BY c.guarded DESC,c.rel', 'ORDER BY (c.rel=''users'') DESC,c.guarded DESC,c.rel'),
        ('skadia_rules.restore()', 'ORDER BY guarded DESC,rel', 'ORDER BY (rel=''users'') DESC,guarded DESC,rel')
    ) AS rules(signature, old_order, new_order) LOOP
        original := pg_get_functiondef(item.signature::regprocedure);
        revised := replace(original,item.new_order,item.old_order);
        IF revised IS NOT DISTINCT FROM original THEN
            RAISE EXCEPTION 'Unexpected directory installation order in %',item.signature;
        END IF;
        EXECUTE revised;
    END LOOP;
END
$$;
DROP FUNCTION skadia_rules.account_rights(skadia_rules.class);
ALTER FUNCTION skadia_rules.account_table_rights(skadia_rules.class) RENAME TO account_rights;
ALTER TABLE skadia_rules.class DROP COLUMN directory_readers;
DO $$
DECLARE request name := public.skadia_db_role('skadia_request');
BEGIN
    IF EXISTS (SELECT FROM pg_roles WHERE rolname=request) THEN
        EXECUTE format('REVOKE SELECT ON public.skadia_accounts FROM %I',request);
    END IF;
END
$$;
UPDATE skadia_rules.predicate_revision SET digest='190d49727042179a7c3c38abb7a920c1';
UPDATE skadia_rules.class SET predicates=replace(predicates::text,
    'FROM public.skadia_accounts WHERE deleted_at IS NOT NULL','FROM users WHERE deleted_at IS NOT NULL')::jsonb
WHERE kind='shared' AND predicates::text LIKE '%FROM public.skadia_accounts WHERE deleted_at IS NOT NULL%';
SELECT skadia_rules.apply_table(c) FROM skadia_rules.class c WHERE rel='users' OR kind='shared';

-- A reference of a row is checked by a condition in the rule of its table. The
-- function visible_row plans a new query for each row it checks, which can take
-- longer than the insert itself when a statement writes thousands of rows.
-- PostgreSQL can expand the condition in place, unless reading the target leads
-- back to the table that is written: a table that refers to itself, or to a
-- part whose own rule reads the whole. Only these references keep the function.
CREATE OR REPLACE FUNCTION skadia_rules.links(r skadia_rules.class, alias_name text, primary_link boolean)
RETURNS text LANGUAGE sql STABLE SET search_path=pg_catalog,skadia_rules,public,pg_temp AS $$
    SELECT string_agg(CASE
        WHEN primary_link THEN format('EXISTS (SELECT FROM %s p WHERE %s)',target,match)
        WHEN cardinality(conkey)=1 AND r.kind<>'series' AND circular THEN
            format('(%1$I.%2$I IS NULL OR skadia_account.visible_row(%3$L,%4$L,%1$I.%2$I))',alias_name,col,target,key)
        ELSE format('(%s OR EXISTS (SELECT FROM %s p WHERE %s%s))',missing,target,match,
            CASE WHEN r.kind='series' THEN ' AND p.user_id=NULLIF(current_setting(''app.current_user_id'',true),'''')::uuid' ELSE '' END)
        END, ' AND ' ORDER BY conname)
    FROM (
        SELECT f.conname,f.conkey,a.attname col,b.attname key,
            EXISTS (WITH RECURSIVE reads AS (SELECT c.rel,c.parent UNION
                SELECT w.rel,w.parent FROM reads JOIN class w ON w.rel=reads.parent)
                SELECT FROM reads WHERE reads.rel=r.rel) AS circular,
            CASE WHEN c.guarded THEN 'skadia_account.' ELSE 'public.' END || quote_ident(c.rel) target,
            (SELECT string_agg(format('p.%I=%I.%I',y.attname,alias_name,x.attname),' AND ' ORDER BY i)
             FROM generate_subscripts(f.conkey,1) i JOIN pg_attribute x ON x.attrelid=f.conrelid AND x.attnum=f.conkey[i]
             JOIN pg_attribute y ON y.attrelid=f.confrelid AND y.attnum=f.confkey[i]) match,
            (SELECT string_agg(format('%I.%I IS NULL',alias_name,x.attname),' OR ' ORDER BY x.attnum)
             FROM pg_attribute x WHERE x.attrelid=f.conrelid AND x.attnum=ANY(f.conkey)) missing
        FROM application_foreign_keys f JOIN class c ON to_regclass(c.rel)=f.confrelid
        JOIN pg_attribute a ON a.attrelid=f.conrelid AND a.attnum=f.conkey[1]
        JOIN pg_attribute b ON b.attrelid=f.confrelid AND b.attnum=f.confkey[1]
        WHERE f.conrelid=r.rel::regclass AND c.kind IN ('own','parent','mixed','series')
          AND cardinality(c.directory)=0 AND (c.rel<>r.rel OR cardinality(f.conkey)=1)
          AND (r.parent IS NOT NULL AND c.rel=r.parent AND a.attname=r.col)=primary_link
    ) refs
$$;

-- The tables with such a reference get their rules again with the next
-- installation step. Until then their previous rules apply, which allow and
-- refuse the same rows.
DELETE FROM skadia_rules.applied WHERE to_regclass(rel) IN (
    SELECT polrelid FROM pg_policy WHERE pg_get_expr(polwithcheck,polrelid) LIKE '%visible_row(%');

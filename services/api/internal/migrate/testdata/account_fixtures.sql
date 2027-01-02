-- Derive independent object keys from the account and the referenced relation.
SET LOCAL search_path=public,skadia_rules,pg_temp;
SET LOCAL jit=off;
CREATE TEMP TABLE subjects AS SELECT n, gen_random_uuid() id, date '2038-01-01'+n AS sample_day FROM generate_series(1,8) n;
CREATE TEMP TABLE result(label text PRIMARY KEY);
CREATE TEMP TABLE expected(label text PRIMARY KEY);

-- Each probe uses the actual privileges of its role. Roll it back even
-- when it succeeds. A constraint failure is not an authorization denial.
CREATE FUNCTION pg_temp.probe(actor name, stmt text) RETURNS int LANGUAGE plpgsql AS $$
DECLARE affected int;
BEGIN
    EXECUTE format('SET LOCAL ROLE %I',actor);
    IF actor=skadia_db_role('skadia_account') OR actor=skadia_db_role('skadia_tool_ro')
        OR actor=skadia_db_role('skadia_tool_rw') THEN
        SET LOCAL search_path=skadia_account,public,pg_temp;
    ELSE
        SET LOCAL search_path=skadia_task,public,pg_temp;
    END IF;
    EXECUTE stmt;
    GET DIAGNOSTICS affected=ROW_COUNT;
    RAISE SQLSTATE 'P9001';
EXCEPTION
    WHEN SQLSTATE 'P9001' THEN RETURN affected;
    WHEN insufficient_privilege OR with_check_option_violation THEN RETURN -1;
    WHEN OTHERS THEN RAISE EXCEPTION '% on %: % (%)',left(stmt,110),actor,SQLERRM,SQLSTATE;
END
$$;

CREATE FUNCTION pg_temp.check_rows(actor name, stmt text, expected_count int) RETURNS void LANGUAGE plpgsql AS $$
DECLARE n int := pg_temp.probe(actor,stmt);
BEGIN
    IF n<>expected_count AND NOT (expected_count=0 AND n=-1 AND NOT starts_with(stmt,'SELECT')) THEN
        RAISE EXCEPTION '% expected % rows, got % for %',actor,expected_count,n,left(stmt,220);
    END IF;
END
$$;

-- The fixtures exercise access checks independently of business checks,
-- cascades and derived values. All changes are local to the test transaction.
-- Keep the generated guards active, including on synthetic writes.
CREATE FUNCTION pg_temp.prepare_table(tab regclass) RETURNS void LANGUAGE plpgsql AS $$
DECLARE obj record;
BEGIN
    FOR obj IN SELECT conname FROM pg_constraint WHERE conrelid=tab AND contype='c' AND conislocal LOOP
        EXECUTE format('ALTER TABLE %s DROP CONSTRAINT %I',tab,obj.conname);
    END LOOP;
    FOR obj IN SELECT tgname FROM pg_trigger WHERE tgrelid=tab AND tgname IN ('skadia_account_guard','skadia_lock_only') LOOP
        EXECUTE format('ALTER TABLE %s ENABLE ALWAYS TRIGGER %I',tab,obj.tgname);
    END LOOP;
END
$$;

CREATE FUNCTION pg_temp.key_for(rel text, idx int) RETURNS uuid LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN rel IS NULL OR rel='users' THEN id ELSE md5(rel||id::text)::uuid END FROM subjects WHERE n=idx
$$;

-- The audit log is seeded first and assigns its own numeric identities.
-- Subjects without a log entry use a key outside the sequence.
CREATE FUNCTION pg_temp.reference_key(rel text, idx int) RETURNS text LANGUAGE plpgsql STABLE AS $$
BEGIN
    IF rel='agent_audit_log' THEN
        RETURN coalesce((SELECT id::text FROM agent_audit_log WHERE user_id=pg_temp.key_for('users',idx)),(-idx)::text);
    END IF;
    RETURN pg_temp.key_for(rel,idx)::text;
END
$$;

CREATE FUNCTION pg_temp.sample(tab regclass, n int, attr pg_attribute) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    typ text := attr.atttypid::regtype::text;
    s record;
BEGIN
    SELECT * INTO STRICT s FROM subjects WHERE subjects.n=$2;
    IF attr.attname='user_id' THEN RETURN s.id; END IF;
    IF tab::text='agent_operations' AND attr.attname='audit_id' THEN RETURN pg_temp.reference_key('agent_audit_log',n); END IF;
    IF typ='uuid' THEN
        RETURN pg_temp.key_for(CASE
            WHEN attr.attname='id' THEN tab::text
            WHEN attr.attname='activity_id' THEN 'activities'
            WHEN attr.attname='segment_version_id' THEN 'segment_versions'
            WHEN attr.attname='segment_id' THEN 'segments'
            ELSE coalesce((SELECT f.confrelid::regclass::text FROM application_foreign_keys f
                WHERE f.conrelid=tab AND attr.attnum=ANY(f.conkey) ORDER BY cardinality(f.conkey) LIMIT 1),
                tab::text||'.'||attr.attname) END,n);
    END IF;
    IF attr.attname='source_type' THEN RETURN 'manual'; END IF;
    IF typ='geometry' THEN
        RETURN 'SRID='||postgis_typmod_srid(attr.atttypmod)||';'||
            replace(upper(postgis_typmod_type(attr.atttypmod)),'GEOMETRY','POINT')||' EMPTY';
    END IF;
    IF typ IN ('date','timestamp with time zone','timestamp without time zone') THEN RETURN s.sample_day; END IF;
    IF typ='text' THEN RETURN 'sample-'||s.id; END IF;
    IF typ='bytea' THEN RETURN 'sample-'||n; END IF;
    IF typ='boolean' THEN RETURN 'false'; END IF;
    IF typ='jsonb' OR typ LIKE '%[]' THEN RETURN '{}'; END IF;
    IF typ IN ('smallint','integer','bigint','real','double precision','xid8','numeric') THEN RETURN n::text; END IF;
    RAISE EXCEPTION 'No sample for %.% of type %',tab,attr.attname,typ;
END
$$;

CREATE FUNCTION pg_temp.example(tab regclass, idx int, overrides jsonb DEFAULT '{}')
RETURNS text LANGUAGE sql AS $$
    SELECT format('INSERT INTO %s (%s) VALUES (%s)',tab,
        string_agg(quote_ident(attname),',' ORDER BY attnum),
        string_agg(quote_nullable(CASE WHEN overrides ? attname::text THEN overrides->>attname::text
            ELSE pg_temp.sample(tab,idx,a) END),',' ORDER BY attnum))
    FROM pg_attribute a WHERE attrelid=tab AND attnum>0 AND NOT attisdropped AND attgenerated='' AND attidentity=''
        AND (attnotnull OR overrides ? attname::text OR attname='user_id' OR
            EXISTS (SELECT FROM skadia_rules.class WHERE rel::regclass=tab AND col=attname))
$$;

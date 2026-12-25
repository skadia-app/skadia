-- Every table the request role may use carries two kinds of rules for that
-- role: a restrictive one with the account condition and a permissive one.
-- This migration adds the restrictive rule; its conditions are those of the
-- permissive rule. The rules that apply to the request role must be the ones
-- earlier migrations installed; any other starting state is refused, and
-- nothing is changed then.

-- The rules need every one of these tables exclusively. Each wait for a lock
-- ends before the server looks for deadlocks (deadlock_timeout, one second by
-- default), so that it is usually not another transaction that fails. The
-- runner starts again after a wait that ran out.
SET LOCAL lock_timeout = '500ms';

-- The account conditions of one table as policy text. Direct ownership uses
-- user_id. Otherwise activity_id must resolve to a visible activity. Foreign
-- keys check existence independently of row security, so a write also needs
-- a visible parent for its secondary references.
CREATE FUNCTION public.skadia_request_conditions(
    target regclass, direct boolean, grant_crud boolean,
    OUT row_condition text, OUT write_condition text)
LANGUAGE plpgsql STABLE STRICT
SET search_path = pg_catalog
AS $$
DECLARE
    fk record;
BEGIN
    IF direct THEN
        row_condition := $expr$user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid$expr$;
    ELSE
        row_condition := 'activity_id IN (SELECT id FROM public.activities)';
    END IF;
    write_condition := row_condition;
    FOR fk IN
        SELECT a.attname AS col, k.confrelid::regclass AS parent
        FROM pg_constraint k
        JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = k.conkey[1]
        WHERE k.contype = 'f' AND k.conrelid = target AND k.confrelid <> 'public.users'::regclass
          AND (grant_crud OR k.confrelid = 'public.activities'::regclass)
          AND (direct OR a.attname <> 'activity_id')
        ORDER BY a.attnum
    LOOP
        IF fk.parent = 'public.activities'::regclass THEN
            write_condition := write_condition || format(
                ' AND (%1$I IS NULL OR public.skadia_visible_activity(%1$I))', fk.col);
        ELSIF fk.parent IN ('public.activity_laps'::regclass, 'public.activity_segment_laps'::regclass) THEN
            write_condition := write_condition || format(
                ' AND (%1$I IS NULL OR %1$I IN (SELECT id FROM %2$s WHERE activity_id = %3$s.activity_id))',
                fk.col, fk.parent, target);
        ELSIF fk.parent IN ('public.devices'::regclass, 'public.gear'::regclass, 'public.tags'::regclass,
                            'public.workouts'::regclass, 'public.user_files'::regclass, 'public.user_privacy_zones'::regclass) THEN
            write_condition := write_condition || format(
                ' AND (%1$I IS NULL OR %1$I IN (SELECT id FROM %2$s))', fk.col, fk.parent);
        ELSE
            RAISE EXCEPTION 'no account rule is known for the foreign key %.% to %', target, fk.col, fk.parent
                USING ERRCODE = '0A000',
                      HINT = 'Drop the foreign key or let it reference a table that has account rules.';
        END IF;
    END LOOP;
END
$$;
REVOKE ALL ON FUNCTION public.skadia_request_conditions(regclass, boolean, boolean) FROM PUBLIC;

-- The restrictive account rule of one table, for reads and writes of the
-- request role.
CREATE FUNCTION public.skadia_request_account_scope(target regclass, direct boolean, grant_crud boolean)
RETURNS void
LANGUAGE plpgsql STRICT
SET search_path = pg_catalog
AS $$
DECLARE
    conditions record;
BEGIN
    SELECT * INTO STRICT conditions FROM public.skadia_request_conditions(target, direct, grant_crud);
    EXECUTE format('CREATE POLICY request_account_scope ON %s AS RESTRICTIVE FOR ALL TO %I USING (%s) WITH CHECK (%s)',
                   target, public.skadia_db_role('skadia_request'), conditions.row_condition, conditions.write_condition);
END
$$;
REVOKE ALL ON FUNCTION public.skadia_request_account_scope(regclass, boolean, boolean) FROM PUBLIC;

-- A table that gets its request rules from now on receives both of them.
CREATE OR REPLACE FUNCTION public.skadia_request_policy(target regclass, direct boolean, grant_crud boolean DEFAULT true)
RETURNS void
LANGUAGE plpgsql STRICT
SET search_path = pg_catalog
AS $$
DECLARE
    scoped name := public.skadia_db_role('skadia_request');
    conditions record;
BEGIN
    -- Hold the same lock as ENABLE across the pre-state read and schema change.
    EXECUTE format('LOCK TABLE ONLY %s IN ACCESS EXCLUSIVE MODE', target);
    INSERT INTO public.skadia_previous_request_rls (relation_name, was_enabled)
    SELECT c.relname, c.relrowsecurity
    FROM pg_class c
    WHERE c.oid = target AND c.relnamespace = 'public'::regnamespace;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'Cannot record request RLS state outside public: %', target;
    END IF;

    SELECT * INTO STRICT conditions FROM public.skadia_request_conditions(target, direct, grant_crud);
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', target);
    EXECUTE format('CREATE POLICY request_account ON %s FOR ALL TO %I USING (%s) WITH CHECK (%s)',
                   target, scoped, conditions.row_condition, conditions.write_condition);
    PERFORM public.skadia_request_account_scope(target, direct, grant_crud);
    IF grant_crud THEN
        EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %s TO %I', target, scoped);
    END IF;
END
$$;

-- What a table the request role may use lacks of the two kinds of rules. No
-- row means every such table has row security, a restrictive rule of the
-- request role for each command the role may run, and a permissive rule that
-- lets it read. A restrictive rule counts when its condition for that command
-- is not simply true: the row condition for reads, updates and deletes, the
-- write condition for inserts and updates. A rule shared with other roles is
-- listed as well; whether it is expected is for the caller to decide.
--
-- The check reads the catalog and does not judge what a condition compares:
-- it cannot tell an account condition from another one, nor which of several
-- restrictive rules of a table is missing. It looks at tables and partitioned
-- tables. Views, materialized views and functions that run with the rights of
-- their owner are not covered, nor is the right to truncate. Objects of
-- extensions and the children of a table, such as partitions and chunks, are
-- left out.
CREATE FUNCTION public.skadia_request_rule_gaps()
RETURNS TABLE (relation regclass, kind text, detail text)
LANGUAGE sql STABLE
SET search_path = pg_catalog
AS $$
    WITH request AS (
        SELECT r.oid FROM pg_roles AS r WHERE r.rolname = public.skadia_db_role('skadia_request')
    ), held AS (
        SELECT c.oid, c.relrowsecurity, c.relowner, request.oid AS role_oid, command.code, command.verb
        FROM pg_class AS c
        CROSS JOIN request
        CROSS JOIN LATERAL (VALUES
            ('r', 'SELECT', has_any_column_privilege(request.oid, c.oid, 'SELECT')),
            ('a', 'INSERT', has_any_column_privilege(request.oid, c.oid, 'INSERT')),
            ('w', 'UPDATE', has_any_column_privilege(request.oid, c.oid, 'UPDATE')),
            ('d', 'DELETE', has_table_privilege(request.oid, c.oid, 'DELETE'))
        ) AS command(code, verb, allowed)
        WHERE command.allowed AND c.relkind IN ('r', 'p')
          AND c.relnamespace NOT IN ('pg_catalog'::regnamespace, 'information_schema'::regnamespace)
          AND NOT EXISTS (SELECT FROM pg_depend AS d
                          WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
          AND NOT EXISTS (SELECT FROM pg_inherits AS i WHERE i.inhrelid = c.oid)
    ), applicable AS (
        SELECT p.polrelid, p.polname, p.polpermissive, p.polcmd, p.polroles = ARRAY[request.oid] AS own,
               pg_get_expr(p.polqual, p.polrelid) AS row_condition,
               COALESCE(pg_get_expr(p.polwithcheck, p.polrelid), pg_get_expr(p.polqual, p.polrelid)) AS write_condition
        FROM pg_policy AS p
        CROSS JOIN request
        WHERE EXISTS (SELECT FROM unnest(p.polroles) AS applies(role_oid)
                      WHERE CASE WHEN applies.role_oid = 0 THEN true
                                 ELSE pg_has_role(request.oid, applies.role_oid, 'USAGE') END)
    )
    SELECT DISTINCT h.oid::regclass, 'row_security_off', 'row security is not enabled'
    FROM held AS h WHERE NOT h.relrowsecurity
    UNION ALL
    SELECT DISTINCT h.oid::regclass, 'owner_rights', 'the request role has the rights of the table owner'
    FROM held AS h WHERE pg_has_role(h.role_oid, h.relowner, 'USAGE')
    UNION ALL
    SELECT h.oid::regclass, 'no_restrictive_rule', 'no restrictive rule of the request role for ' || h.verb
    FROM held AS h
    WHERE NOT EXISTS (SELECT FROM applicable AS a
                      WHERE a.polrelid = h.oid AND a.own AND NOT a.polpermissive
                        AND a.polcmd IN ('*', h.code)
                        AND (h.code = 'a' OR a.row_condition IS DISTINCT FROM 'true')
                        AND (h.code NOT IN ('a', 'w') OR a.write_condition IS DISTINCT FROM 'true'))
    UNION ALL
    SELECT h.oid::regclass, 'no_permissive_read_rule', 'no permissive rule lets the request role read'
    FROM held AS h
    WHERE h.code = 'r'
      AND NOT EXISTS (SELECT FROM applicable AS a
                      WHERE a.polrelid = h.oid AND a.polpermissive
                        AND a.polcmd IN ('*', 'r') AND a.row_condition IS DISTINCT FROM 'false')
    UNION ALL
    SELECT DISTINCT h.oid::regclass, 'shared_rule', a.polname::text
    FROM held AS h JOIN applicable AS a ON a.polrelid = h.oid
    WHERE NOT a.own
$$;
REVOKE ALL ON FUNCTION public.skadia_request_rule_gaps() FROM PUBLIC;

DO $install$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    marker CONSTANT text := 'Skadia request account scope v1: ';
    refusal CONSTANT text := 'Cannot require both request rules: ';
    unchanged CONSTANT text := ' Nothing was changed.';
    account CONSTANT text := $c$user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid$c$;
    request_oid oid;
    -- The expected rules: relation, policy, permissive, command, the two
    -- conditions, and whether this migration adds the rule.
    rules jsonb;
    rule record;
    found record;
    shape jsonb;
    shapes jsonb := '[]'::jsonb;
    scope_shapes jsonb;
    lock_list text;
    caller_path text;
    problem text;
    advice text;
BEGIN
    SELECT oid INTO request_oid FROM pg_catalog.pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    IF request_oid IS NULL THEN
        RAISE EXCEPTION '%incompatible request role %', refusal, request_role
            USING ERRCODE = '0A000',
                  HINT = pg_catalog.format('The role must exist and must not log in or pass row security '
                      || '(ALTER ROLE %I NOLOGIN NOSUPERUSER NOBYPASSRLS).', request_role) || unchanged;
    END IF;

    -- The rules of each table as the earlier migrations wrote them. The first
    -- list holds the tables whose account rule is built from their foreign
    -- keys, with the two settings they were built with.
    SELECT pg_catalog.jsonb_agg(pg_catalog.to_jsonb(listed)) INTO rules
    FROM (
        SELECT family.relation, 'request_account' AS policy, true AS permissive, 'ALL' AS command,
               NULL::text AS row_condition, NULL::text AS write_condition, family.direct, family.grant_crud
        FROM (VALUES
            ('activities', true, true), ('activity_climb_pro_events', false, true), ('activity_climbs', false, true),
            ('activity_derived_recompute_queue', true, true), ('activity_detected_laps', false, true),
            ('activity_developer_apps', false, true), ('activity_dive_gases', false, true),
            ('activity_dive_settings', false, true), ('activity_edits', true, true),
            ('activity_enrichment_meta', false, true), ('activity_enrichments', false, true),
            ('activity_events', false, true), ('activity_fusion_memberships', true, true),
            ('activity_gear_assignments', true, true), ('activity_gear_removals', false, true),
            ('activity_geo_tags', false, true), ('activity_hr_data', false, true), ('activity_intervals', false, true),
            ('activity_jumps', false, true), ('activity_laps', false, true), ('activity_lengths', false, true),
            ('activity_lift_candidates', false, true), ('activity_photos', true, true),
            ('activity_privacy_sections', false, true), ('activity_rr_intervals', false, true),
            ('activity_segment_laps', false, true), ('activity_sensors', false, true), ('activity_sets', false, true),
            ('activity_split_summaries', false, true), ('activity_splits', false, true), ('activity_stops', false, true),
            ('activity_tag_removals', false, true), ('activity_tags', false, true),
            ('activity_time_in_zone', false, true), ('activity_tracks', false, true),
            ('activity_value_check_cache', true, true), ('activity_value_decisions', true, true),
            ('activity_value_transitions', true, true), ('activity_weather', false, true),
            ('user_files', true, false), ('user_privacy_zones', true, false), ('workouts', true, false),
            ('tags', true, false), ('gear', true, false), ('devices', true, false),
            ('recording_groups', true, false), ('recording_group_members', false, false)
        ) AS family(relation, direct, grant_crud)
        UNION ALL
        SELECT other.*, NULL::boolean, NULL::boolean
        FROM (VALUES
            ('enrichment_errors', 'request_enrichment_errors', true, 'SELECT', $c$EXISTS (
                SELECT FROM public.activities AS parent
                WHERE parent.id = enrichment_errors.activity_id
                  AND parent.user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid)$c$, NULL),
            ('user_enrichment_settings', 'request_activity_title_settings', true, 'SELECT', account, NULL),
            ('user_enrichment_settings', 'request_lift_scope', false, 'SELECT', account, NULL),
            ('best_efforts', 'request_best_effort_account', false, 'ALL', account || $c$ AND EXISTS (
                SELECT FROM public.activities AS parent
                WHERE parent.id = best_efforts.activity_id AND parent.user_id = best_efforts.user_id)$c$, 'same'),
            ('best_efforts', 'request_best_effort_read', true, 'SELECT', 'true', NULL),
            ('best_effort_exclusions', 'request_best_effort_account', false, 'ALL', account || $c$ AND EXISTS (
                SELECT FROM public.activities AS parent
                WHERE parent.id = best_effort_exclusions.activity_id
                  AND parent.user_id = best_effort_exclusions.user_id)$c$, 'same'),
            ('best_effort_exclusions', 'request_best_effort_read', true, 'SELECT', 'true', NULL),
            ('best_effort_exclusions', 'request_best_effort_insert', true, 'INSERT', NULL, 'true'),
            ('best_effort_exclusions', 'request_best_effort_delete', true, 'DELETE', 'true', NULL),
            ('segment_efforts', 'request_lift_scope', false, 'SELECT', account || $c$ AND EXISTS (
                SELECT FROM public.skadia_activity_lift_refs AS r
                WHERE r.segment_effort_id = segment_efforts.id
                  AND r.activity_id = segment_efforts.activity_id AND r.user_id = segment_efforts.user_id)$c$, NULL),
            ('segment_efforts', 'request_lift_read', true, 'SELECT', 'true', NULL),
            ('segments', 'request_lift_scope', false, 'SELECT', $c$EXISTS (
                SELECT FROM public.segment_efforts AS e
                WHERE e.activity_id = NULLIF(pg_catalog.current_setting('skadia.activity_detail_id', true), '')::uuid
                  AND e.segment_id = segments.id)
                AND (visibility = 'public'
                     OR created_by = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid
                     OR (visibility = 'shared' AND access_scope_id IS NOT NULL
                         AND public.skadia_current_user_can_view_access_scope(access_scope_id)))$c$, NULL),
            ('segments', 'request_segments_of_active_accounts', false, 'SELECT',
                $c$created_by = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid
                OR (segment_type = 'lift' AND osm_lift_id IS NOT NULL)
                OR public.skadia_account_active(created_by)$c$, NULL),
            ('segments', 'request_lift_read', true, 'SELECT', 'true', NULL),
            ('workouts', 'request_workout_read_account', false, 'SELECT', account, NULL),
            ('workout_steps', 'request_workout_read_account', false, 'SELECT', $c$EXISTS (
                SELECT FROM public.workouts AS parent
                WHERE parent.id = workout_steps.workout_id
                  AND parent.user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid)$c$, NULL),
            ('workout_steps', 'request_workout_read', true, 'SELECT', 'true', NULL),
            ('notifications', 'request_notification_account', false, 'SELECT', account, NULL),
            ('notifications', 'request_notification_read', true, 'SELECT', 'true', NULL)
        ) AS other(relation, policy, permissive, command, row_condition, write_condition)
    ) AS listed;

    IF EXISTS (SELECT FROM pg_catalog.jsonb_array_elements(rules) AS listed
               WHERE pg_catalog.to_regclass(pg_catalog.format('public.%I', listed->>'relation')) IS NULL) THEN
        RAISE EXCEPTION '%a table of the earlier request rules is missing', refusal
            USING ERRCODE = '0A000', HINT = 'Finish the earlier upgrade steps first.' || unchanged;
    END IF;
    SELECT pg_catalog.string_agg(pg_catalog.format('ONLY public.%I', known.relation), ', ' ORDER BY known.relation)
    INTO lock_list
    FROM (SELECT DISTINCT listed->>'relation' AS relation FROM pg_catalog.jsonb_array_elements(rules) AS listed) AS known;
    EXECUTE 'LOCK TABLE ' || lock_list || ' IN ACCESS EXCLUSIVE MODE';

    -- Fill in the built conditions. The restrictive account rule this
    -- migration adds mirrors the permissive one: same command and the same
    -- conditions for rows and for writes.
    BEGIN
        WITH listed AS (
            SELECT r.relation, r.policy, r.permissive, r.command,
                   COALESCE(built.row_condition, r.row_condition) AS row_condition,
                   -- Gear takes row locks through an UPDATE grant, but no gear write.
                   CASE WHEN r.direct IS NULL THEN CASE WHEN r.write_condition = 'same' THEN r.row_condition ELSE r.write_condition END
                        WHEN r.relation = 'gear' THEN 'false'
                        ELSE built.write_condition END AS write_condition
            FROM pg_catalog.jsonb_to_recordset(rules) AS r(relation text, policy text, permissive boolean, command text,
                row_condition text, write_condition text, direct boolean, grant_crud boolean)
            LEFT JOIN LATERAL public.skadia_request_conditions(
                pg_catalog.format('public.%I', r.relation)::regclass, r.direct, r.grant_crud) AS built ON r.direct IS NOT NULL
        )
        SELECT pg_catalog.jsonb_agg(pg_catalog.to_jsonb(complete) ORDER BY complete.relation, complete.policy) INTO rules
        FROM (
            SELECT listed.*, false AS added FROM listed
            UNION ALL
            SELECT listed.relation, 'request_account_scope', false, listed.command, listed.row_condition,
                   listed.write_condition, true
            FROM listed WHERE listed.policy IN ('request_account', 'request_enrichment_errors')
        ) AS complete;
    EXCEPTION WHEN feature_not_supported THEN
        GET STACKED DIAGNOSTICS problem = MESSAGE_TEXT, advice = PG_EXCEPTION_HINT;
        RAISE EXCEPTION '%', refusal || problem
            USING ERRCODE = '0A000', HINT = advice || ' Then start the upgrade again.' || unchanged;
    END;

    -- The name of the new rule and the scratch name used below must be free.
    FOR found IN
        SELECT DISTINCT r.relation, p.polname::text AS policy
        FROM pg_catalog.jsonb_to_recordset(rules) AS r(relation text, added boolean)
        JOIN pg_catalog.pg_policy AS p ON p.polrelid = pg_catalog.format('public.%I', r.relation)::regclass
        WHERE (r.added AND p.polname = 'request_account_scope') OR p.polname = 'skadia_expected_request_rule'
        ORDER BY 1, 2
    LOOP
        RAISE EXCEPTION '%public.% already has a policy named %', refusal, found.relation, found.policy
            USING ERRCODE = '0A000',
                  HINT = pg_catalog.format('Rename or drop that policy (ALTER POLICY %I ON public.%I '
                      || 'RENAME TO <other name>), then start the upgrade again.', found.policy, found.relation) || unchanged;
    END LOOP;

    -- A role that inherits the request role and reads through a policy of its
    -- own would have those reads filtered by the new restrictive rule.
    FOR found IN
        SELECT r.relation, member.rolname
        FROM pg_catalog.jsonb_to_recordset(rules) AS r(relation text, added boolean)
        JOIN pg_catalog.pg_class AS c ON c.oid = pg_catalog.format('public.%I', r.relation)::regclass
        JOIN pg_catalog.pg_roles AS member ON member.oid <> request_oid AND NOT (member.rolsuper OR member.rolbypassrls)
            AND pg_catalog.pg_has_role(member.oid, request_oid, 'USAGE')
            AND (c.relforcerowsecurity OR NOT pg_catalog.pg_has_role(member.oid, c.relowner, 'USAGE'))
        WHERE r.added AND EXISTS (
            SELECT FROM pg_catalog.pg_policy AS p
            WHERE p.polrelid = c.oid AND p.polpermissive AND p.polroles <> ARRAY[request_oid]
              AND EXISTS (SELECT FROM pg_catalog.unnest(p.polroles) AS applies(role_oid)
                          WHERE CASE WHEN applies.role_oid = 0 THEN true
                                     ELSE pg_catalog.pg_has_role(member.oid, applies.role_oid, 'USAGE') END))
        ORDER BY r.relation, member.rolname
    LOOP
        RAISE EXCEPTION '%role % inherits the request role and has a policy of its own on public.%',
            refusal, found.rolname, found.relation
            USING ERRCODE = '0A000',
                  HINT = pg_catalog.format('Separate that role from the request role (REVOKE %I FROM %I), '
                      || 'then start the upgrade again.', request_role, found.rolname) || unchanged;
    END LOOP;

    -- Install the new rules, then read every expected rule in the form the
    -- catalog gives it. A rule that is already expected is created once under
    -- a scratch name for that comparison and dropped again.
    FOR rule IN
        SELECT r.*, CASE WHEN r.added THEN r.policy ELSE 'skadia_expected_request_rule' END AS created_as,
               pg_catalog.format(' ON public.%I AS %s FOR %s TO %I%s%s', r.relation,
                   CASE WHEN r.permissive THEN 'PERMISSIVE' ELSE 'RESTRICTIVE' END, r.command, request_role,
                   COALESCE(' USING (' || pg_catalog.regexp_replace(r.row_condition, '\s+', ' ', 'g') || ')', ''),
                   COALESCE(' WITH CHECK (' || pg_catalog.regexp_replace(r.write_condition, '\s+', ' ', 'g') || ')', '')
               ) AS definition
        FROM pg_catalog.jsonb_to_recordset(rules) AS r(relation text, policy text, permissive boolean, command text,
            row_condition text, write_condition text, added boolean)
        ORDER BY r.relation, r.policy
    LOOP
        EXECUTE pg_catalog.format('CREATE POLICY %I', rule.created_as) || rule.definition;
        SELECT pg_catalog.jsonb_build_array(p.polpermissive, p.polcmd::text,
                   pg_catalog.pg_get_expr(p.polqual, p.polrelid), pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid))
        INTO STRICT shape
        FROM pg_catalog.pg_policy AS p
        WHERE p.polrelid = pg_catalog.format('public.%I', rule.relation)::regclass AND p.polname = rule.created_as;
        shapes := shapes || pg_catalog.jsonb_build_object('relation', rule.relation, 'policy', rule.policy, 'shape', shape,
            'restore', pg_catalog.format('CREATE POLICY %I', rule.policy) || rule.definition || ';');
        IF NOT rule.added THEN
            EXECUTE pg_catalog.format('DROP POLICY skadia_expected_request_rule ON public.%I', rule.relation);
        END IF;
    END LOOP;

    -- Every rule that applies to the request role on a table it may use must
    -- be one of the expected rules. A rule is known by what it does, not by
    -- its name. The refusal says how the rule reaches the request role.
    FOR found IN
        SELECT pg_catalog.format('%I.%I', n.nspname, c.relname) AS relation, p.polname::text AS policy,
               (SELECT known->>'restore' FROM pg_catalog.jsonb_array_elements(shapes) AS known
                WHERE pg_catalog.format('public.%I', known->>'relation')::pg_catalog.regclass = c.oid
                  AND known->>'policy' = p.polname) AS restore,
               CASE WHEN 0 = ANY (p.polroles) THEN 'PUBLIC'
                    WHEN request_oid = ANY (p.polroles) THEN pg_catalog.format('role %I', request_role)
                    ELSE (SELECT pg_catalog.format('role %I, which role %I inherits', via.rolname, request_role)
                          FROM pg_catalog.pg_roles AS via
                          WHERE via.oid = ANY (p.polroles) AND pg_catalog.pg_has_role(request_oid, via.oid, 'USAGE')
                          ORDER BY via.rolname LIMIT 1)
               END AS whom
        FROM pg_catalog.pg_policy AS p
        JOIN pg_catalog.pg_class AS c ON c.oid = p.polrelid
        JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
        WHERE EXISTS (SELECT FROM pg_catalog.unnest(p.polroles) AS applies(role_oid)
                      WHERE CASE WHEN applies.role_oid = 0 THEN true
                                 ELSE pg_catalog.pg_has_role(request_oid, applies.role_oid, 'USAGE') END)
          AND (EXISTS (SELECT FROM pg_catalog.jsonb_array_elements(shapes) AS known
                       WHERE pg_catalog.format('public.%I', known->>'relation')::pg_catalog.regclass = c.oid)
               OR EXISTS (SELECT FROM public.skadia_request_rule_gaps() AS gap
                          WHERE gap.relation = c.oid AND gap.kind = 'shared_rule' AND gap.detail = p.polname))
          AND NOT (p.polroles = ARRAY[request_oid] AND EXISTS (
              SELECT FROM pg_catalog.jsonb_array_elements(shapes) AS known
              WHERE pg_catalog.format('public.%I', known->>'relation')::pg_catalog.regclass = c.oid
                AND known->'shape' = pg_catalog.jsonb_build_array(p.polpermissive, p.polcmd::text,
                        pg_catalog.pg_get_expr(p.polqual, p.polrelid), pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid))))
        ORDER BY 1, 2
    LOOP
        IF found.restore IS NOT NULL THEN
            RAISE EXCEPTION '%policy % on % differs from the one Skadia installed',
                refusal, found.policy, found.relation
                USING ERRCODE = '0A000',
                      HINT = pg_catalog.format('Drop it (DROP POLICY %I ON %s) and restore the original, then '
                          || 'start the upgrade again: ', found.policy, found.relation) || found.restore || unchanged;
        END IF;
        RAISE EXCEPTION '%policy % on % applies to % and is not one Skadia installed',
            refusal, found.policy, found.relation, found.whom
            USING ERRCODE = '0A000',
                  HINT = CASE WHEN found.whom = 'PUBLIC'
                              THEN pg_catalog.format('A policy for PUBLIC applies to every role, also to %I. ', request_role)
                              ELSE '' END
                      || pg_catalog.format('Limit the policy to the roles it is meant for (ALTER POLICY %I ON %s '
                      || 'TO <role>) or drop it, then start the upgrade again. If it replaced a policy Skadia installed, '
                      || 'restore that one as well; the upgrade names it while it is missing.',
                      found.policy, found.relation) || unchanged;
    END LOOP;
    -- And every expected rule must be there.
    FOR found IN
        SELECT known->>'relation' AS relation, known->>'policy' AS policy, known->>'restore' AS restore
        FROM pg_catalog.jsonb_array_elements(shapes) AS known
        WHERE NOT EXISTS (
            SELECT FROM pg_catalog.pg_policy AS p
            WHERE p.polrelid = pg_catalog.format('public.%I', known->>'relation')::regclass
              AND p.polroles = ARRAY[request_oid]
              AND known->'shape' = pg_catalog.jsonb_build_array(p.polpermissive, p.polcmd::text,
                      pg_catalog.pg_get_expr(p.polqual, p.polrelid), pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid)))
        ORDER BY 1, 2
    LOOP
        RAISE EXCEPTION '%public.% lacks the policy % for role %', refusal, found.relation, found.policy, request_role
            USING ERRCODE = '0A000',
                  HINT = 'Restore it, then start the upgrade again: ' || found.restore || unchanged;
    END LOOP;

    -- The general check covers any other table the request role may use. The
    -- hint names whose rights let the request role use the table.
    FOR found IN
        SELECT gap.relation, gap.kind, gap.detail,
               COALESCE((SELECT pg_catalog.string_agg(DISTINCT CASE WHEN held.grantee = 0 THEN 'PUBLIC'
                             ELSE pg_catalog.quote_ident(pg_catalog.pg_get_userbyid(held.grantee)) END, ', ')
                         FROM (SELECT (pg_catalog.aclexplode(c.relacl)).grantee
                               FROM pg_catalog.pg_class AS c WHERE c.oid = gap.relation
                               UNION ALL
                               SELECT (pg_catalog.aclexplode(a.attacl)).grantee
                               FROM pg_catalog.pg_attribute AS a WHERE a.attrelid = gap.relation AND NOT a.attisdropped
                              ) AS held
                         WHERE held.grantee = 0 OR pg_catalog.pg_has_role(request_oid, held.grantee, 'USAGE')),
                        pg_catalog.quote_ident(request_role)) AS holders
        FROM public.skadia_request_rule_gaps() AS gap
        -- A rule shared with other roles was refused above.
        WHERE gap.kind <> 'shared_rule'
        ORDER BY gap.kind NOT IN ('row_security_off', 'owner_rights'), gap.relation::text, gap.kind DESC, gap.detail
    LOOP
        RAISE EXCEPTION '%role % may use % but %', refusal, request_role, found.relation, found.detail
            USING ERRCODE = '0A000',
                  HINT = CASE found.kind
                      WHEN 'row_security_off' THEN pg_catalog.format(
                          'Enable row security again (ALTER TABLE %s ENABLE ROW LEVEL SECURITY) or revoke the rights of '
                          || '%s on that table, then start the upgrade again.', found.relation, found.holders)
                      WHEN 'owner_rights' THEN pg_catalog.format(
                          'Remove %I from the role that owns the table, then start the upgrade again.', request_role)
                      ELSE pg_catalog.format(
                          'Revoke the rights of %s on that table or give the table both kinds of rules for %I, then '
                          || 'start the upgrade again.', found.holders, request_role)
                  END || unchanged;
    END LOOP;

    -- Remember the added rules by content. Names instead of catalog OIDs and
    -- a fixed search path keep the note valid after a restore from a backup.
    caller_path := pg_catalog.current_setting('search_path');
    PERFORM pg_catalog.set_config('search_path', 'pg_catalog', true);
    SELECT pg_catalog.jsonb_object_agg(c.relname, pg_catalog.jsonb_build_array(
               p.polpermissive, p.polcmd::text, p.polroles = ARRAY[request_oid],
               pg_catalog.pg_get_expr(p.polqual, p.polrelid), pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid)))
    INTO scope_shapes
    FROM pg_catalog.jsonb_to_recordset(rules) AS r(relation text, added boolean)
    JOIN pg_catalog.pg_class AS c ON c.oid = pg_catalog.format('public.%I', r.relation)::pg_catalog.regclass
    JOIN pg_catalog.pg_policy AS p ON p.polrelid = c.oid AND p.polname = 'request_account_scope'
    WHERE r.added;
    PERFORM pg_catalog.set_config('search_path', caller_path, true);
    FOR found IN SELECT scope.key AS relation, scope.value AS shape FROM pg_catalog.jsonb_each(scope_shapes) AS scope
    LOOP
        EXECUTE pg_catalog.format('COMMENT ON POLICY request_account_scope ON public.%I IS %L',
            found.relation, marker || found.shape::text);
    END LOOP;
END
$install$;

-- Installation-local rollback state. Store names rather than catalog OIDs
-- so a full database backup can restore the snapshot.
CREATE TABLE public.skadia_previous_request_rls (
    relation_name name PRIMARY KEY,
    was_enabled boolean NOT NULL
);
REVOKE ALL ON TABLE public.skadia_previous_request_rls FROM PUBLIC;

DO $$
DECLARE
    scoped name := public.skadia_db_role('skadia_request');
    grantee name;
BEGIN
    -- Do not let installation defaults expose rollback state to other roles.
    FOR grantee IN
        SELECT DISTINCT r.rolname
        FROM pg_catalog.pg_class c
        CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) a
        JOIN pg_catalog.pg_roles r ON r.oid = a.grantee
        WHERE c.oid = 'public.skadia_previous_request_rls'::regclass
          AND a.grantee <> c.relowner
    LOOP
        EXECUTE format('REVOKE ALL ON TABLE public.skadia_previous_request_rls FROM %I', grantee);
    END LOOP;

    -- Refuse to adopt a pre-existing cluster role, including one with memberships.
    EXECUTE format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS', scoped);
    EXECUTE format('COMMENT ON ROLE %I IS %L', scoped, 'Skadia database role for ' || current_database());
    EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', scoped);
END
$$;

-- A self-reference in the activities policy would recursively expand the
-- same policy. Keep this lookup under the caller's row security, without
-- SQL function inlining.
CREATE FUNCTION public.skadia_visible_activity(activity uuid) RETURNS boolean
LANGUAGE sql STABLE STRICT SECURITY INVOKER SET search_path = pg_catalog
AS $$ SELECT EXISTS (SELECT FROM public.activities WHERE id = activity) $$;
REVOKE ALL ON FUNCTION public.skadia_visible_activity(uuid) FROM PUBLIC;

-- Direct ownership uses user_id. Otherwise activity_id must resolve to a
-- visible activity. Foreign keys check existence independently of
-- row security. Require a visible parent for secondary references on write.
CREATE FUNCTION public.skadia_request_policy(target regclass, direct boolean, grant_crud boolean DEFAULT true)
RETURNS void
LANGUAGE plpgsql STRICT
SET search_path = pg_catalog
AS $$
DECLARE
    scoped name := public.skadia_db_role('skadia_request');
    predicate text;
    write_check text;
    fk record;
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

    IF direct THEN
        predicate := $expr$user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid$expr$;
    ELSE
        predicate := 'activity_id IN (SELECT id FROM public.activities)';
    END IF;
    write_check := predicate;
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
            write_check := write_check || format(
                ' AND (%1$I IS NULL OR public.skadia_visible_activity(%1$I))', fk.col);
        ELSIF fk.parent IN ('public.activity_laps'::regclass, 'public.activity_segment_laps'::regclass) THEN
            write_check := write_check || format(
                ' AND (%1$I IS NULL OR %1$I IN (SELECT id FROM %2$s WHERE activity_id = %3$s.activity_id))',
                fk.col, fk.parent, target);
        ELSIF fk.parent IN ('public.devices'::regclass, 'public.gear'::regclass, 'public.tags'::regclass,
                            'public.workouts'::regclass, 'public.user_files'::regclass, 'public.user_privacy_zones'::regclass) THEN
            write_check := write_check || format(
                ' AND (%1$I IS NULL OR %1$I IN (SELECT id FROM %2$s))', fk.col, fk.parent);
        ELSE
            RAISE EXCEPTION 'Missing request ownership rule for %.% referencing %', target, fk.col, fk.parent;
        END IF;
    END LOOP;

    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', target);
    EXECUTE format('CREATE POLICY request_account ON %s FOR ALL TO %I USING (%s) WITH CHECK (%s)',
                   target, scoped, predicate, write_check);
    IF grant_crud THEN
        EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %s TO %I', target, scoped);
    END IF;
END
$$;
REVOKE ALL ON FUNCTION public.skadia_request_policy(regclass, boolean, boolean) FROM PUBLIC;

SELECT public.skadia_request_policy('public.activities', true);
SELECT public.skadia_request_policy('public.activity_climb_pro_events', false);
SELECT public.skadia_request_policy('public.activity_climbs', false);
SELECT public.skadia_request_policy('public.activity_derived_recompute_queue', true);
SELECT public.skadia_request_policy('public.activity_detected_laps', false);
SELECT public.skadia_request_policy('public.activity_developer_apps', false);
SELECT public.skadia_request_policy('public.activity_dive_gases', false);
SELECT public.skadia_request_policy('public.activity_dive_settings', false);
SELECT public.skadia_request_policy('public.activity_edits', true);
SELECT public.skadia_request_policy('public.activity_enrichment_meta', false);
SELECT public.skadia_request_policy('public.activity_enrichments', false);
SELECT public.skadia_request_policy('public.activity_events', false);
SELECT public.skadia_request_policy('public.activity_fusion_memberships', true);
SELECT public.skadia_request_policy('public.activity_gear_assignments', true);
SELECT public.skadia_request_policy('public.activity_geo_tags', false);
SELECT public.skadia_request_policy('public.activity_hr_data', false);
SELECT public.skadia_request_policy('public.activity_intervals', false);
SELECT public.skadia_request_policy('public.activity_jumps', false);
SELECT public.skadia_request_policy('public.activity_laps', false);
SELECT public.skadia_request_policy('public.activity_lengths', false);
SELECT public.skadia_request_policy('public.activity_lift_candidates', false);
SELECT public.skadia_request_policy('public.activity_photos', true);
SELECT public.skadia_request_policy('public.activity_privacy_sections', false);
SELECT public.skadia_request_policy('public.activity_rr_intervals', false);
SELECT public.skadia_request_policy('public.activity_segment_laps', false);
SELECT public.skadia_request_policy('public.activity_sensors', false);
SELECT public.skadia_request_policy('public.activity_sets', false);
SELECT public.skadia_request_policy('public.activity_split_summaries', false);
SELECT public.skadia_request_policy('public.activity_splits', false);
SELECT public.skadia_request_policy('public.activity_stops', false);
SELECT public.skadia_request_policy('public.activity_tag_removals', false);
SELECT public.skadia_request_policy('public.activity_tags', false);
SELECT public.skadia_request_policy('public.activity_time_in_zone', false);
SELECT public.skadia_request_policy('public.activity_tracks', false);
SELECT public.skadia_request_policy('public.activity_value_check_cache', true);
SELECT public.skadia_request_policy('public.activity_value_decisions', true);
SELECT public.skadia_request_policy('public.activity_value_transitions', true);
SELECT public.skadia_request_policy('public.activity_weather', false);

-- Only identifiers are needed to check file, zone and workout references.
SELECT public.skadia_request_policy('public.user_files', true, false);
SELECT public.skadia_request_policy('public.user_privacy_zones', true, false);
SELECT public.skadia_request_policy('public.workouts', true, false);

-- Invoker triggers check gear and device ownership, maintain tag counts,
-- and remove fusion sources from recording groups (including deferred sync).
SELECT public.skadia_request_policy('public.tags', true, false);
SELECT public.skadia_request_policy('public.gear', true, false);
SELECT public.skadia_request_policy('public.devices', true, false);
SELECT public.skadia_request_policy('public.recording_groups', true, false);
SELECT public.skadia_request_policy('public.recording_group_members', false, false);
-- Row locks require an UPDATE grant, but no gear write is needed.
ALTER POLICY request_account ON public.gear WITH CHECK (false);
DO $$
DECLARE
    scoped name := public.skadia_db_role('skadia_request');
BEGIN
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.skadia_visible_activity(uuid) TO %I', scoped);
    EXECUTE format('GRANT SELECT (id) ON public.user_files, public.user_privacy_zones, public.workouts TO %I', scoped);
    EXECUTE format('GRANT SELECT (id, user_id, is_system, system_code, name), UPDATE (activity_count) ON public.tags TO %I', scoped);
    EXECUTE format('GRANT SELECT (id, user_id), UPDATE (id) ON public.gear TO %I', scoped);
    EXECUTE format('GRANT SELECT (id, user_id) ON public.devices TO %I', scoped);
    EXECUTE format('GRANT SELECT (group_id, activity_id), DELETE ON public.recording_group_members TO %I', scoped);
    EXECUTE format('GRANT SELECT (id, primary_activity_id, primary_choice), UPDATE (primary_activity_id, primary_choice), DELETE ON public.recording_groups TO %I', scoped);
END
$$;

-- Keep users inaccessible. Only the installed activity triggers may advance
-- the cache generation, including when a parent row is already deleted.
CREATE OR REPLACE FUNCTION public.invalidate_fusion_cache() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF TG_RELID NOT IN ('public.activities'::regclass, 'public.activity_fusion_memberships'::regclass)
       OR TG_WHEN <> 'AFTER' OR TG_LEVEL <> 'ROW' THEN
        RAISE EXCEPTION 'unexpected fusion cache trigger';
    END IF;
    UPDATE public.users
       SET fusion_invalidation_seq = fusion_invalidation_seq + 1,
           fusion_invalidated_at = clock_timestamp()
     WHERE id = CASE WHEN TG_OP = 'DELETE' THEN OLD.user_id ELSE NEW.user_id END;
    RETURN NULL;
END
$$;

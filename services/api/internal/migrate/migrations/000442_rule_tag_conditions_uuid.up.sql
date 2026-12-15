-- 000442_rule_tag_conditions_uuid.up.sql
--
-- Migrates automation_rules has_tag/tags conditions from tag names to canonical
-- lowercase tag_id UUIDs, preserving rule-matching parity for legacy array-only
-- activity tags:
--   1. Inside a FORCE-RLS-safe per-user loop (works under NOBYPASSRLS roles),
--      materializes resolvable array-only activities.tags associations into
--      activity_tags for existing tags owned by that user (exact case first,
--      unambiguous case-insensitive fallback), respecting activity_tag_removals
--      and system modifier eligibility/flags, and updates tags.activity_count.
--   2. Converts has_tag and tags condition operands in automation_rules
--      (conditions, condition_groups, branches) from tag names to canonical
--      lowercase tag_id UUIDs (exact case first, unambiguous CI fallback;
--      existing UUIDs lowercased; ambiguous or unresolvable names left intact).

SELECT pg_advisory_xact_lock(hashtext('skadia_rule_tag_conditions_uuid'), 1);

-- Protect the per-user rule snapshots through the last rewrite. Existing
-- writers must finish first. Plain readers can continue during conversion.
LOCK TABLE public.automation_rules IN EXCLUSIVE MODE;

CREATE OR REPLACE FUNCTION pg_temp.skadia_resolve_tag_uuid_for_user(p_uid UUID, p_raw TEXT)
RETURNS TEXT
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_trimmed TEXT;
    v_match_id TEXT;
    v_match_cnt INT;
    v_uuid_re CONSTANT TEXT := '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
BEGIN
    IF p_raw IS NULL THEN
        RETURN NULL;
    END IF;

    v_trimmed := btrim(p_raw);
    IF v_trimmed = '' THEN
        RETURN NULL;
    END IF;

    -- Older editors stored labels, which can themselves look like UUIDs.
    -- Prefer a real owned ID on re-runs, then resolve the original label.
    IF v_trimmed ~* v_uuid_re THEN
        IF EXISTS (SELECT 1 FROM tags WHERE user_id = p_uid AND id = v_trimmed::uuid) THEN
            RETURN lower(v_trimmed);
        END IF;
    END IF;

    -- 1. Exact case-sensitive match (raw, then trimmed).
    SELECT lower(id::text) INTO v_match_id
    FROM tags
    WHERE user_id = p_uid AND name = p_raw
    LIMIT 1;
    IF v_match_id IS NOT NULL THEN
        RETURN v_match_id;
    END IF;

    IF v_trimmed <> p_raw THEN
        SELECT lower(id::text) INTO v_match_id
        FROM tags
        WHERE user_id = p_uid AND name = v_trimmed
        LIMIT 1;
        IF v_match_id IS NOT NULL THEN
            RETURN v_match_id;
        END IF;
    END IF;

    -- 2. Unambiguous case-insensitive fallback.
    SELECT MIN(lower(id::text)), COUNT(*)
    INTO v_match_id, v_match_cnt
    FROM tags
    WHERE user_id = p_uid AND lower(name) = lower(v_trimmed);

    IF v_match_cnt = 1 AND v_match_id IS NOT NULL THEN
        RETURN v_match_id;
    END IF;

    -- Keep deleted IDs in lists so other resolvable items can still migrate.
    IF v_trimmed ~* v_uuid_re THEN
        RETURN lower(v_trimmed);
    END IF;
    RETURN NULL;
END;
$$;

CREATE OR REPLACE FUNCTION pg_temp.skadia_rewrite_tag_conditions_to_uuid(p_uid UUID, p_conds JSONB)
RETURNS JSONB
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_out JSONB := '[]'::jsonb;
    v_elem JSONB;
    v_resolved TEXT;
    v_arr_out JSONB;
    v_item JSONB;
    v_all_resolved BOOLEAN;
BEGIN
    IF p_conds IS NULL OR jsonb_typeof(p_conds) <> 'array' THEN
        RETURN p_conds;
    END IF;

    FOR v_elem IN SELECT value FROM jsonb_array_elements(p_conds) LOOP
        IF jsonb_typeof(v_elem) = 'object'
           AND (v_elem->>'field') IN ('has_tag', 'tags')
           AND (v_elem ? 'value')
        THEN
            IF jsonb_typeof(v_elem->'value') = 'string' THEN
                v_resolved := pg_temp.skadia_resolve_tag_uuid_for_user(p_uid, v_elem->>'value');
                IF v_resolved IS NOT NULL THEN
                    v_elem := jsonb_set(v_elem, '{value}', to_jsonb(v_resolved), false);
                END IF;
            ELSIF jsonb_typeof(v_elem->'value') = 'array' THEN
                v_arr_out := '[]'::jsonb;
                v_all_resolved := true;
                FOR v_item IN SELECT value FROM jsonb_array_elements(v_elem->'value') LOOP
                    IF jsonb_typeof(v_item) <> 'string' THEN
                        v_all_resolved := false;
                        EXIT;
                    END IF;
                    v_resolved := pg_temp.skadia_resolve_tag_uuid_for_user(p_uid, v_item #>> '{}');
                    IF v_resolved IS NOT NULL THEN
                        v_arr_out := v_arr_out || to_jsonb(v_resolved);
                    ELSE
                        v_all_resolved := false;
                        EXIT;
                    END IF;
                END LOOP;
                IF v_all_resolved AND jsonb_array_length(v_arr_out) = jsonb_array_length(v_elem->'value') THEN
                    v_elem := jsonb_set(v_elem, '{value}', v_arr_out, false);
                END IF;
            END IF;
        END IF;
        v_out := v_out || jsonb_build_array(v_elem);
    END LOOP;

    RETURN v_out;
END;
$$;

CREATE OR REPLACE FUNCTION pg_temp.skadia_rewrite_groups_to_uuid(p_uid UUID, p_groups JSONB)
RETURNS JSONB
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_out JSONB := '[]'::jsonb;
    v_grp JSONB;
BEGIN
    IF p_groups IS NULL OR jsonb_typeof(p_groups) <> 'array' THEN
        RETURN p_groups;
    END IF;

    FOR v_grp IN SELECT value FROM jsonb_array_elements(p_groups) LOOP
        IF jsonb_typeof(v_grp) = 'object' AND jsonb_typeof(v_grp->'conditions') = 'array' THEN
            v_grp := jsonb_set(
                v_grp,
                '{conditions}',
                pg_temp.skadia_rewrite_tag_conditions_to_uuid(p_uid, v_grp->'conditions'),
                false
            );
        END IF;
        v_out := v_out || jsonb_build_array(v_grp);
    END LOOP;

    RETURN v_out;
END;
$$;

CREATE OR REPLACE FUNCTION pg_temp.skadia_rewrite_branches_to_uuid(p_uid UUID, p_branches JSONB)
RETURNS JSONB
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_out JSONB := '[]'::jsonb;
    v_br JSONB;
BEGIN
    IF p_branches IS NULL OR jsonb_typeof(p_branches) <> 'array' THEN
        RETURN p_branches;
    END IF;

    FOR v_br IN SELECT value FROM jsonb_array_elements(p_branches) LOOP
        IF jsonb_typeof(v_br) = 'object' AND jsonb_typeof(v_br->'condition_groups') = 'array' THEN
            v_br := jsonb_set(
                v_br,
                '{condition_groups}',
                pg_temp.skadia_rewrite_groups_to_uuid(p_uid, v_br->'condition_groups'),
                false
            );
        END IF;
        v_out := v_out || jsonb_build_array(v_br);
    END LOOP;

    RETURN v_out;
END;
$$;

-- Both the upgrade and older archives need the same membership repair.
-- NULL selects all activities of the owner during migration. Restore passes
-- only newly imported IDs. Suppress modifier sync while repairing names.
CREATE OR REPLACE FUNCTION skadia_materialize_legacy_tag_memberships(p_uid UUID, p_activity_ids UUID[])
RETURNS UUID[]
LANGUAGE plpgsql
SET search_path = public, pg_temp
AS $$
DECLARE
    v_affected_tag_ids UUID[];
    v_prev_skip TEXT := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), '');
    v_prev_rename TEXT := COALESCE(current_setting('skadia.tag_rename_in_progress', true), '');
BEGIN
    PERFORM set_config('skadia.skip_system_modifier_tag_sync', 'true', true);
    PERFORM set_config('skadia.tag_rename_in_progress', 'true', true);
    WITH user_tags AS (
        SELECT
            t.id,
            t.name,
            lower(t.name) AS lower_name,
            t.is_system,
            t.system_code,
            COUNT(*) OVER (PARTITION BY lower(t.name)) AS lower_cnt
        FROM tags t
        WHERE t.user_id = p_uid
    ),
    act_elems AS (
        SELECT
            a.id AS activity_id,
            a.sport_type,
            COALESCE(a.is_indoor, false) AS is_indoor,
            COALESCE(a.is_commute, false) AS is_commute,
            COALESCE(a.is_virtual, false) AS is_virtual,
            COALESCE(a.is_electric, false) AS is_electric,
            elem, pos
        FROM activities a
        CROSS JOIN LATERAL unnest(COALESCE(a.tags, ARRAY[]::text[])) WITH ORDINALITY AS x(elem, pos)
        WHERE a.user_id = p_uid
          AND (p_activity_ids IS NULL OR a.id = ANY(p_activity_ids))
    ),
    resolved AS (
        SELECT
            ae.activity_id, ae.pos, ae.elem,
            COALESCE(t_exact.name, t_trim.name, t_ci.name) AS canonical_name,
            COALESCE(t_exact.id, t_trim.id, t_ci.id) AS tag_id,
            COALESCE(t_exact.is_system, t_trim.is_system, t_ci.is_system) AS is_system,
            COALESCE(t_exact.system_code, t_trim.system_code, t_ci.system_code) AS system_code,
            ae.sport_type,
            ae.is_indoor,
            ae.is_commute,
            ae.is_virtual,
            ae.is_electric
        FROM act_elems ae
        LEFT JOIN user_tags t_exact
            ON t_exact.name = ae.elem
        LEFT JOIN user_tags t_trim
            ON t_exact.id IS NULL
           AND t_trim.name = btrim(ae.elem)
        LEFT JOIN user_tags t_ci
            ON t_exact.id IS NULL
           AND t_trim.id IS NULL
           AND t_ci.lower_name = lower(btrim(ae.elem))
           AND t_ci.lower_cnt = 1
    ),
    -- Use one eligibility decision for the name cache and the junctions.
    -- Otherwise saving the cached names can restore a removed assignment.
    memberships AS (
        SELECT
            r.activity_id, r.tag_id, r.pos, r.elem, r.canonical_name,
            r.tag_id IS NOT NULL AND NOT EXISTS (
                SELECT 1
                FROM activity_tag_removals atr
                WHERE atr.activity_id = r.activity_id
                  AND atr.tag_id = r.tag_id
            ) AND (
                NOT r.is_system
                OR COALESCE(r.system_code, '') NOT IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
                OR (r.system_code = 'is_indoor'   AND r.is_indoor)
                OR (r.system_code = 'is_commute'  AND r.is_commute)
                OR (r.system_code = 'is_virtual'  AND r.is_virtual)
                OR (r.system_code = 'is_electric' AND r.sport_type = 'cycling' AND r.is_electric)
            ) AS eligible,
            CASE
                WHEN r.is_system AND r.system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
                    THEN 'system'
                WHEN NOT r.is_system AND r.canonical_name IN ('AMRAP', 'EMOM') THEN 'enrichment'
                WHEN NOT r.is_system AND r.canonical_name = 'Intervalltraining' THEN 'rule'
                ELSE 'migration'
            END AS assigned_by
        FROM resolved r
    ),
    -- Preserve unresolved entries, including ambiguous names, in array order.
    -- Filter inside the aggregate so removing the last name yields an empty array.
    canonical AS (
        SELECT activity_id, COALESCE(
            array_agg(name ORDER BY first_pos) FILTER (WHERE tag_id IS NULL OR eligible),
            ARRAY[]::text[]
        ) AS names
        FROM (
            SELECT activity_id, tag_id, eligible, COALESCE(canonical_name, elem) AS name, min(pos) AS first_pos
            FROM memberships
            GROUP BY activity_id, tag_id, eligible, COALESCE(canonical_name, elem),
                     CASE WHEN tag_id IS NULL THEN pos END
        ) AS ordered
        GROUP BY activity_id
    ),
    normalized AS (
        UPDATE activities a
        SET tags = c.names
        FROM canonical c
        WHERE a.user_id = p_uid AND a.id = c.activity_id
          AND a.tags IS DISTINCT FROM c.names
    ),
    inserted AS (
        INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
        SELECT DISTINCT e.activity_id, e.tag_id, e.assigned_by
        FROM memberships e
        WHERE e.eligible
        ON CONFLICT (activity_id, tag_id) DO NOTHING
        RETURNING tag_id
    )
    SELECT array_agg(DISTINCT tag_id)
    INTO v_affected_tag_ids
    FROM inserted;
    PERFORM set_config('skadia.tag_rename_in_progress', v_prev_rename, true);
    PERFORM set_config('skadia.skip_system_modifier_tag_sync', v_prev_skip, true);
    RETURN v_affected_tag_ids;
END;
$$;

DO $$
DECLARE
    v_prev_uid TEXT := COALESCE(current_setting('app.current_user_id', true), '');
    v_uid UUID;
    v_affected_tag_ids UUID[];
    v_rule RECORD;
    v_new_conds JSONB;
    v_new_groups JSONB;
    v_new_branches JSONB;
BEGIN
    BEGIN
        FOR v_uid IN SELECT id FROM users ORDER BY id LOOP
            PERFORM set_config('app.current_user_id', v_uid::text, true);

            -- 1. Materialize resolvable legacy array-only activities.tags entries into
            --    activity_tags before converting has_tag/tags rule conditions to UUIDs.
            v_affected_tag_ids := skadia_materialize_legacy_tag_memberships(v_uid, NULL);

            IF v_affected_tag_ids IS NOT NULL AND cardinality(v_affected_tag_ids) > 0 THEN
                PERFORM 1 FROM tags WHERE id = ANY(v_affected_tag_ids) ORDER BY id FOR NO KEY UPDATE;

                UPDATE tags t
                SET activity_count = (
                    SELECT COUNT(*)
                    FROM activity_tags atg
                    WHERE atg.tag_id = t.id
                )
                WHERE t.id = ANY(v_affected_tag_ids);
            END IF;

            -- 2. Rewrite has_tag / tags conditions in automation_rules from names to
            --    canonical lowercase tag_id UUIDs.
            FOR v_rule IN
                SELECT id, conditions, condition_groups, branches
                FROM automation_rules
                WHERE user_id = v_uid
                ORDER BY id
            LOOP
                v_new_conds := pg_temp.skadia_rewrite_tag_conditions_to_uuid(v_uid, v_rule.conditions);
                v_new_groups := pg_temp.skadia_rewrite_groups_to_uuid(v_uid, v_rule.condition_groups);
                v_new_branches := pg_temp.skadia_rewrite_branches_to_uuid(v_uid, v_rule.branches);

                IF v_new_conds IS DISTINCT FROM v_rule.conditions
                   OR v_new_groups IS DISTINCT FROM v_rule.condition_groups
                   OR v_new_branches IS DISTINCT FROM v_rule.branches
                THEN
                    UPDATE automation_rules
                    SET conditions = v_new_conds,
                        condition_groups = v_new_groups,
                        branches = v_new_branches
                    WHERE id = v_rule.id AND user_id = v_uid;
                END IF;
            END LOOP;
        END LOOP;
    EXCEPTION WHEN OTHERS THEN
        PERFORM set_config('app.current_user_id', v_prev_uid, true);
        RAISE;
    END;

    PERFORM set_config('app.current_user_id', v_prev_uid, true);
END $$;

DROP FUNCTION IF EXISTS pg_temp.skadia_rewrite_branches_to_uuid(UUID, JSONB);
DROP FUNCTION IF EXISTS pg_temp.skadia_rewrite_groups_to_uuid(UUID, JSONB);
DROP FUNCTION IF EXISTS pg_temp.skadia_rewrite_tag_conditions_to_uuid(UUID, JSONB);
DROP FUNCTION IF EXISTS pg_temp.skadia_resolve_tag_uuid_for_user(UUID, TEXT);

-- 000442_rule_tag_conditions_uuid.down.sql
--
-- Reverses 000442_rule_tag_conditions_uuid.up.sql:
--   - Rewrites has_tag/tags condition tag UUIDs in automation_rules
--     (conditions, condition_groups, branches) back to live tag names inside a
--     FORCE-RLS-safe per-user loop. Missing or deleted tag UUIDs are left
--     untouched without failing rollback.
--
-- Documented one-way non-destructive data normalization (intentionally not
-- undone on down migration):
--   - Materialization of legacy array-only activities.tags associations into
--     activity_tags and the resulting tags.activity_count reconciliation.

SELECT pg_advisory_xact_lock(hashtext('skadia_rule_tag_conditions_uuid'), 1);

-- Protect rule snapshots during rollback just as during the upgrade.
LOCK TABLE public.automation_rules IN EXCLUSIVE MODE;

CREATE OR REPLACE FUNCTION pg_temp.skadia_rewrite_tag_conditions_to_name(p_uid UUID, p_conds JSONB)
RETURNS JSONB
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_out JSONB := '[]'::jsonb;
    v_elem JSONB;
    v_val TEXT;
    v_name TEXT;
    v_arr_out JSONB;
    v_item JSONB;
    v_item_val TEXT;
    v_all_resolved BOOLEAN;
    v_uuid_re CONSTANT TEXT := '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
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
                v_val := btrim(v_elem->>'value');
                IF v_val ~* v_uuid_re THEN
                    SELECT name INTO v_name
                    FROM tags
                    WHERE user_id = p_uid AND id = v_val::uuid;

                    IF v_name IS NOT NULL THEN
                        v_elem := jsonb_set(v_elem, '{value}', to_jsonb(v_name), false);
                    END IF;
                END IF;
            ELSIF jsonb_typeof(v_elem->'value') = 'array' THEN
                v_arr_out := '[]'::jsonb;
                v_all_resolved := true;
                FOR v_item IN SELECT value FROM jsonb_array_elements(v_elem->'value') LOOP
                    IF jsonb_typeof(v_item) <> 'string' THEN
                        v_all_resolved := false;
                        EXIT;
                    END IF;
                    v_item_val := btrim(v_item #>> '{}');
                    IF v_item_val ~* v_uuid_re THEN
                        SELECT name INTO v_name
                        FROM tags
                        WHERE user_id = p_uid AND id = v_item_val::uuid;

                        IF v_name IS NOT NULL THEN
                            v_arr_out := v_arr_out || to_jsonb(v_name);
                        ELSE
                            v_arr_out := v_arr_out || to_jsonb(v_item_val);
                        END IF;
                    ELSE
                        v_arr_out := v_arr_out || to_jsonb(v_item_val);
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

CREATE OR REPLACE FUNCTION pg_temp.skadia_rewrite_groups_to_name(p_uid UUID, p_groups JSONB)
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
                pg_temp.skadia_rewrite_tag_conditions_to_name(p_uid, v_grp->'conditions'),
                false
            );
        END IF;
        v_out := v_out || jsonb_build_array(v_grp);
    END LOOP;

    RETURN v_out;
END;
$$;

CREATE OR REPLACE FUNCTION pg_temp.skadia_rewrite_branches_to_name(p_uid UUID, p_branches JSONB)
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
                pg_temp.skadia_rewrite_groups_to_name(p_uid, v_br->'condition_groups'),
                false
            );
        END IF;
        v_out := v_out || jsonb_build_array(v_br);
    END LOOP;

    RETURN v_out;
END;
$$;

DO $$
DECLARE
    v_prev_uid TEXT := COALESCE(current_setting('app.current_user_id', true), '');
    v_uid UUID;
    v_rule RECORD;
    v_new_conds JSONB;
    v_new_groups JSONB;
    v_new_branches JSONB;
BEGIN
    BEGIN
        FOR v_uid IN SELECT id FROM users ORDER BY id LOOP
            PERFORM set_config('app.current_user_id', v_uid::text, true);

            FOR v_rule IN
                SELECT id, conditions, condition_groups, branches
                FROM automation_rules
                WHERE user_id = v_uid
                ORDER BY id
            LOOP
                v_new_conds := pg_temp.skadia_rewrite_tag_conditions_to_name(v_uid, v_rule.conditions);
                v_new_groups := pg_temp.skadia_rewrite_groups_to_name(v_uid, v_rule.condition_groups);
                v_new_branches := pg_temp.skadia_rewrite_branches_to_name(v_uid, v_rule.branches);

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

DROP FUNCTION IF EXISTS pg_temp.skadia_rewrite_branches_to_name(UUID, JSONB);
DROP FUNCTION IF EXISTS pg_temp.skadia_rewrite_groups_to_name(UUID, JSONB);
DROP FUNCTION IF EXISTS pg_temp.skadia_rewrite_tag_conditions_to_name(UUID, JSONB);

DROP FUNCTION IF EXISTS skadia_materialize_legacy_tag_memberships(UUID, UUID[]);

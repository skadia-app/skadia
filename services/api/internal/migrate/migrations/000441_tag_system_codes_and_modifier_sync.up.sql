-- 000441_tag_system_codes_and_modifier_sync.up.sql
--
-- Tag system_code identity and unified modifier/count/rename synchronization:
--   1. Adds tags.system_code with CHECK (system_code IS NULL OR is_system IS TRUE)
--      and verified partial UNIQUE index (user_id, system_code)
--      WHERE system_code IS NOT NULL.
--   2. Adds skadia_ensure_system_tag(...) with bounded name disambiguation
--      (never hijacks existing user custom tags).
--   3. FORCE-RLS-safe per-user backfill (works under NOBYPASSRLS migration roles):
--      - Stage A: recovers system_code on renamed system tags via automation_rules
--      - Stage B: backfills canonical and disambiguated system/weather tags and
--        promotes existing 'Wettkampf' tags to system_code='race', consolidating
--        historical multi-case variants onto the single deterministic winner
--      - Recomputes tags.has_automation using structured, jsonb_typeof-guarded SQL
--   4. Materializes AMRAP/EMOM orphans with automated enrichment provenance,
--      normalizes Intervalltraining ownership, enforces is_virtual =>
--      exclude_from_heatmap with stale heatmap/Terra Incognita cleanup, and
--      recomputes tags.activity_count.
--   5. Consolidates all 4 system modifier triggers into:
--      - BEFORE INSERT OR UPDATE ON activities: trg_sync_system_flags_and_tags
--        (pure row coherence + unconditional is_virtual => exclude_from_heatmap;
--        no tag locks in BEFORE so unrelated updates never lock tags and lock
--        order stays strictly activities -> tags)
--      - AFTER INSERT OR UPDATE ON activities: trg_sync_system_modifier_junctions
--        (single junction sync for all 4 modifiers, acquires FOR UPDATE directly
--        in deterministic tags.id order only when modifier state changes)
--      - Updates prevent_virtual_tag_removal (direct modifier deletes take
--        parent and modifier locks without waiting), junction-delete,
--        BEFORE UPDATE rename-propagation (all tags, deduplicating, GUC-safe,
--        locks activities before tags), activity_count triggers (separate
--        FOR UPDATE lock before recounting with a fresh statement snapshot), and
--        skadia_resync_system_modifier_tags (activities -> tags lock order).

SELECT pg_advisory_xact_lock(hashtext('skadia_tag_system_codes_and_modifier_sync'), 1);

-- 1. tags.system_code column, CHECK constraint, verified partial unique index.
ALTER TABLE public.tags ADD COLUMN IF NOT EXISTS system_code TEXT;

DO $$
DECLARE
    v_condef TEXT;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO v_condef
    FROM pg_constraint
    WHERE conname = 'chk_tags_system_code_requires_system'
      AND conrelid = 'public.tags'::regclass;

    IF v_condef IS NULL THEN
        ALTER TABLE public.tags
            ADD CONSTRAINT chk_tags_system_code_requires_system
            CHECK (system_code IS NULL OR is_system IS TRUE);
    ELSIF v_condef !~* 'is_system\s+is\s+true' THEN
        ALTER TABLE public.tags
            DROP CONSTRAINT chk_tags_system_code_requires_system;
        ALTER TABLE public.tags
            ADD CONSTRAINT chk_tags_system_code_requires_system
            CHECK (system_code IS NULL OR is_system IS TRUE);
    END IF;
END $$;

CREATE UNIQUE INDEX IF NOT EXISTS idx_tags_user_system_code
    ON public.tags (user_id, system_code)
    WHERE system_code IS NOT NULL;

DO $$
DECLARE
    v_idx_ok BOOLEAN;
    v_idx_def TEXT;
BEGIN
    SELECT
        i.indisunique
        AND pg_get_indexdef(i.indexrelid) ~* '^CREATE UNIQUE INDEX idx_tags_user_system_code ON public\.tags USING btree \(user_id, system_code\) WHERE \(system_code IS NOT NULL\)$',
        pg_get_indexdef(i.indexrelid)
    INTO v_idx_ok, v_idx_def
    FROM pg_index i
    JOIN pg_class c ON c.oid = i.indexrelid
    JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = 'public'
      AND c.relname = 'idx_tags_user_system_code'
      AND i.indrelid = 'public.tags'::regclass;

    IF NOT COALESCE(v_idx_ok, false) THEN
        RAISE EXCEPTION 'idx_tags_user_system_code on public.tags has unexpected definition: %', COALESCE(v_idx_def, '<missing>');
    END IF;
END $$;

-- 2. Anti-hijacking system tag helper with bounded name disambiguation.
CREATE OR REPLACE FUNCTION skadia_ensure_system_tag(
    p_user_id UUID,
    p_system_code TEXT,
    p_default_name TEXT,
    p_color TEXT,
    p_text_color TEXT,
    p_category TEXT DEFAULT 'system',
    p_description TEXT DEFAULT ''
) RETURNS UUID
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_tag_id UUID;
    v_candidate TEXT;
    v_i INT;
BEGIN
    SELECT id INTO v_tag_id
    FROM tags
    WHERE user_id = p_user_id AND system_code = p_system_code;
    IF v_tag_id IS NOT NULL THEN
        RETURN v_tag_id;
    END IF;

    FOR v_i IN 0..102 LOOP
        IF v_i = 0 THEN
            v_candidate := p_default_name;
        ELSIF v_i = 1 THEN
            v_candidate := p_default_name || ' (System)';
        ELSIF v_i = 2 THEN
            v_candidate := p_default_name || ' (' || p_system_code || ')';
        ELSE
            v_candidate := p_default_name || ' (' || p_system_code || '-' || (v_i - 2)::text || ')';
        END IF;

        BEGIN
            INSERT INTO tags (
                user_id, name, color, text_color, category,
                is_system, is_auto, description, system_code
            )
            VALUES (
                p_user_id, v_candidate, p_color, p_text_color, p_category,
                true, false, p_description, p_system_code
            )
            RETURNING id INTO v_tag_id;
            RETURN v_tag_id;
        EXCEPTION WHEN unique_violation THEN
            SELECT id INTO v_tag_id
            FROM tags
            WHERE user_id = p_user_id AND system_code = p_system_code;
            IF v_tag_id IS NOT NULL THEN
                RETURN v_tag_id;
            END IF;
        END;
    END LOOP;

    RAISE EXCEPTION 'failed to ensure system tag % for user % after bounded disambiguation',
        p_system_code, p_user_id;
END;
$$;

-- 3. FORCE-RLS-safe per-user backfill for tags.system_code, race consolidation,
--    and tags.has_automation.
DO $$
DECLARE
    v_prev_uid TEXT := COALESCE(current_setting('app.current_user_id', true), '');
    v_prev_rename TEXT := COALESCE(current_setting('skadia.tag_rename_in_progress', true), '');
    v_uid UUID;
    v_map RECORD;
    v_tag_id UUID;
    v_winner_name TEXT;
    v_race_candidates UUID[];
    v_loser RECORD;
    v_race_map JSONB;
    v_entry JSONB;
    v_losing_id UUID;
    v_losing_name TEXT;
    v_uuid_re CONSTANT TEXT := '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
BEGIN
    BEGIN
        FOR v_uid IN SELECT id FROM users ORDER BY id LOOP
            PERFORM set_config('app.current_user_id', v_uid::text, true);

            -- Stage A: Recover system_code on renamed system tags via automation_rules.
            FOR v_map IN
                SELECT * FROM (VALUES
                    ('round_trip',    'round_trip'),
                    ('frost',         'frost'),
                    ('nacht',         'nacht'),
                    ('lift_detected', 'lift'),
                    ('commute_auto',  'is_commute')
                ) AS m(system_type, system_code)
            LOOP
                IF EXISTS (
                    SELECT 1 FROM tags
                    WHERE user_id = v_uid AND system_code = v_map.system_code
                ) THEN
                    CONTINUE;
                END IF;

                SELECT (act.elem->'params'->>'tag_id')::uuid
                INTO v_tag_id
                FROM automation_rules ar
                CROSS JOIN LATERAL (
                    SELECT elem
                    FROM jsonb_array_elements(
                        CASE
                            WHEN jsonb_typeof(ar.branches) = 'array' AND jsonb_array_length(ar.branches) > 0 THEN '[]'::jsonb
                            WHEN jsonb_typeof(ar.actions) = 'array' THEN ar.actions
                            ELSE '[]'::jsonb
                        END
                    ) AS elem
                    UNION ALL
                    SELECT act_elem AS elem
                    FROM jsonb_array_elements(
                        CASE
                            WHEN jsonb_typeof(ar.branches) = 'array' AND jsonb_array_length(ar.branches) > 0 THEN ar.branches
                            ELSE '[]'::jsonb
                        END
                    ) AS br
                    CROSS JOIN LATERAL jsonb_array_elements(
                        CASE
                            WHEN jsonb_typeof(br) = 'object' AND jsonb_typeof(br->'actions') = 'array' THEN br->'actions'
                            ELSE '[]'::jsonb
                        END
                    ) AS act_elem
                ) AS act
                WHERE ar.user_id = v_uid
                  AND ar.is_system = true
                  AND ar.system_type = v_map.system_type
                  AND jsonb_typeof(act.elem) = 'object'
                  AND act.elem->>'action' = 'add_tag'
                  AND jsonb_typeof(act.elem->'params') = 'object'
                  AND COALESCE(act.elem->'params'->>'tag_id', '') ~* v_uuid_re
                LIMIT 1;

                IF v_tag_id IS NOT NULL THEN
                    UPDATE tags
                    SET system_code = v_map.system_code
                    WHERE id = v_tag_id
                      AND user_id = v_uid
                      AND is_system IS TRUE
                      AND system_code IS NULL;
                END IF;
            END LOOP;

            -- Stage B1: Canonical and disambiguated name recovery for standard system tags.
            FOR v_map IN
                SELECT * FROM (VALUES
                    ('Rundtour', 'round_trip'),
                    ('E-Bike',   'is_electric'),
                    ('Pendeln',  'is_commute'),
                    ('Indoor',   'is_indoor'),
                    ('virtuell', 'is_virtual'),
                    ('Frost',    'frost'),
                    ('Nacht',    'nacht'),
                    ('Lift',     'lift'),
                    ('manuell',  'manual_entry')
                ) AS m(canon_name, system_code)
            LOOP
                IF NOT EXISTS (
                    SELECT 1 FROM tags
                    WHERE user_id = v_uid AND system_code = v_map.system_code
                ) THEN
                    SELECT id INTO v_tag_id
                    FROM tags
                    WHERE user_id = v_uid
                      AND is_system IS TRUE
                      AND system_code IS NULL
                      AND (
                          name = v_map.canon_name
                          OR name = v_map.canon_name || ' (System)'
                          OR name = v_map.canon_name || ' (' || v_map.system_code || ')'
                          OR name ~ ('^' || regexp_replace(v_map.canon_name, '([.^$*+?()[\]{}|\\-])', '\\\1', 'g') || ' \(' || v_map.system_code || '-[0-9]+\)$')
                      )
                    ORDER BY
                        (name = v_map.canon_name) DESC,
                        (name = v_map.canon_name || ' (System)') DESC,
                        (name = v_map.canon_name || ' (' || v_map.system_code || ')') DESC,
                        created_at ASC,
                        id ASC
                    LIMIT 1;

                    IF v_tag_id IS NOT NULL THEN
                        UPDATE tags
                        SET system_code = v_map.system_code
                        WHERE id = v_tag_id AND user_id = v_uid;
                    END IF;
                END IF;
            END LOOP;

            -- Stage B2: Canonical and disambiguated name recovery for weather system tags.
            FOR v_map IN
                SELECT * FROM (VALUES
                    ('sonnig',   'weather_sunny'),
                    ('bewölkt',  'weather_cloudy'),
                    ('Regen',    'weather_rain'),
                    ('Schnee',   'weather_snow'),
                    ('Nebel',    'weather_fog'),
                    ('Gewitter', 'weather_thunderstorm')
                ) AS m(canon_name, system_code)
            LOOP
                IF NOT EXISTS (
                    SELECT 1 FROM tags
                    WHERE user_id = v_uid AND system_code = v_map.system_code
                ) THEN
                    SELECT id INTO v_tag_id
                    FROM tags
                    WHERE user_id = v_uid
                      AND is_system IS TRUE
                      AND category = 'weather'
                      AND system_code IS NULL
                      AND (
                          name = v_map.canon_name
                          OR name = v_map.canon_name || ' (System)'
                          OR name = v_map.canon_name || ' (' || v_map.system_code || ')'
                          OR name ~ ('^' || regexp_replace(v_map.canon_name, '([.^$*+?()[\]{}|\\-])', '\\\1', 'g') || ' \(' || v_map.system_code || '-[0-9]+\)$')
                      )
                    ORDER BY
                        (name = v_map.canon_name) DESC,
                        (name = v_map.canon_name || ' (System)') DESC,
                        (name = v_map.canon_name || ' (' || v_map.system_code || ')') DESC,
                        created_at ASC,
                        id ASC
                    LIMIT 1;

                    IF v_tag_id IS NOT NULL THEN
                        UPDATE tags
                        SET system_code = v_map.system_code
                        WHERE id = v_tag_id AND user_id = v_uid;
                    END IF;
                END IF;
            END LOOP;

            -- Stage B3: Promote existing 'Wettkampf' tag (or recover disambiguated
            -- system race tag). Use the same candidate set for promotion and
            -- consolidation. A disambiguated name alone is insufficient to
            -- identify a system tag.
            SELECT array_agg(id) INTO v_race_candidates
            FROM tags
            WHERE user_id = v_uid
              AND system_code IS NULL
              AND (
                  lower(name) = 'wettkampf'
                  OR (
                      is_system IS TRUE
                      AND (
                          name = 'Wettkampf (System)'
                          OR name = 'Wettkampf (race)'
                          OR name ~ '^Wettkampf \(race-[0-9]+\)$'
                      )
                  )
              );

            SELECT id, name INTO v_tag_id, v_winner_name
            FROM tags
            WHERE user_id = v_uid AND system_code = 'race'
            LIMIT 1;

            IF v_tag_id IS NULL THEN
                SELECT id, name INTO v_tag_id, v_winner_name
                FROM tags
                WHERE user_id = v_uid
                  AND id = ANY(v_race_candidates)
                ORDER BY
                    (is_system IS TRUE AND name = 'Wettkampf') DESC,
                    (name = 'Wettkampf') DESC,
                    (is_system IS TRUE AND name = 'Wettkampf (System)') DESC,
                    (is_system IS TRUE AND name = 'Wettkampf (race)') DESC,
                    (is_system IS TRUE AND name ~ '^Wettkampf \(race-[0-9]+\)$') DESC,
                    is_system DESC NULLS LAST,
                    is_auto DESC NULLS LAST,
                    created_at ASC,
                    id ASC
                LIMIT 1;

                IF v_tag_id IS NOT NULL THEN
                    UPDATE tags
                    SET is_system = true,
                        category = 'system',
                        is_auto = false,
                        system_code = 'race'
                    WHERE id = v_tag_id AND user_id = v_uid;
                END IF;
            END IF;

            IF v_tag_id IS NOT NULL THEN
                PERFORM set_config('skadia.tag_rename_in_progress', 'true', true);
                v_race_map := '[]'::jsonb;
                FOR v_loser IN
                    SELECT id, name
                    FROM tags
                    WHERE user_id = v_uid
                      AND id = ANY(v_race_candidates)
                      AND id <> v_tag_id
                    ORDER BY id
                LOOP
                    v_race_map := v_race_map || jsonb_build_array(jsonb_build_object(
                        'losing_tag_id', v_loser.id::text,
                        'winning_tag_id', v_tag_id::text,
                        'losing_name', v_loser.name,
                        'winning_name', v_winner_name
                    ));

                    INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
                    SELECT atg.activity_id, v_tag_id, atg.assigned_by
                    FROM activity_tags atg
                    WHERE atg.tag_id = v_loser.id
                    ON CONFLICT (activity_id, tag_id) DO NOTHING;

                    DELETE FROM activity_tags
                    WHERE tag_id = v_loser.id;

                    UPDATE activities
                    SET tags = CASE
                        WHEN v_winner_name = ANY(COALESCE(tags, ARRAY[]::text[])) THEN array_remove(tags, v_loser.name)
                        ELSE array_replace(tags, v_loser.name, v_winner_name)
                    END
                    WHERE user_id = v_uid
                      AND v_loser.name = ANY(COALESCE(tags, ARRAY[]::text[]));

                    INSERT INTO activity_tag_removals (activity_id, tag_id, removed_at)
                    SELECT atr.activity_id, v_tag_id, atr.removed_at
                    FROM activity_tag_removals atr
                    WHERE atr.tag_id = v_loser.id
                      AND NOT EXISTS (
                          SELECT 1 FROM activity_tags atg
                          WHERE atg.activity_id = atr.activity_id AND atg.tag_id = v_tag_id
                      )
                    ON CONFLICT (activity_id, tag_id) DO NOTHING;

                    DELETE FROM activity_tag_removals
                    WHERE tag_id = v_loser.id;

                    INSERT INTO route_tags (route_id, tag_id)
                    SELECT rt.route_id, v_tag_id
                    FROM route_tags rt
                    WHERE rt.tag_id = v_loser.id
                    ON CONFLICT (route_id, tag_id) DO NOTHING;

                    DELETE FROM route_tags
                    WHERE tag_id = v_loser.id;

                    UPDATE tag_zones
                    SET tag_id = v_tag_id, updated_at = NOW()
                    WHERE tag_id = v_loser.id
                      AND NOT EXISTS (SELECT 1 FROM tag_zones WHERE tag_id = v_tag_id);
                END LOOP;

                -- Rewrite all automation_rules references (actions, branches, conditions,
                -- condition_groups — both UUID and exact losing variant names) using the
                -- recorded consolidation map BEFORE retiring losing tag rows.
                FOR v_entry IN
                    SELECT elem FROM jsonb_array_elements(v_race_map) AS elem
                LOOP
                    v_losing_id := (v_entry->>'losing_tag_id')::uuid;
                    v_losing_name := v_entry->>'losing_name';

                    UPDATE automation_rules ar
                    SET
                        actions = CASE
                            WHEN jsonb_typeof(ar.actions) = 'array' THEN COALESCE((
                                SELECT jsonb_agg(
                                    CASE
                                        WHEN jsonb_typeof(a.elem) = 'object'
                                         AND a.elem->>'action' IN ('add_tag', 'remove_tag')
                                         AND jsonb_typeof(a.elem->'params') = 'object'
                                         AND lower(COALESCE(a.elem->'params'->>'tag_id', '')) = lower(v_losing_id::text)
                                        THEN jsonb_set(a.elem, '{params,tag_id}', to_jsonb(v_tag_id::text), false)
                                        ELSE a.elem
                                    END
                                    ORDER BY a.ord
                                )
                                FROM jsonb_array_elements(ar.actions) WITH ORDINALITY AS a(elem, ord)
                            ), '[]'::jsonb)
                            ELSE ar.actions
                        END,
                        conditions = CASE
                            WHEN jsonb_typeof(ar.conditions) = 'array' THEN COALESCE((
                                SELECT jsonb_agg(
                                    CASE
                                        WHEN jsonb_typeof(c.elem) = 'object'
                                         AND c.elem->>'field' IN ('has_tag', 'tags')
                                         AND jsonb_typeof(c.elem->'value') = 'string'
                                         AND lower(btrim(c.elem->>'value')) = lower(v_losing_id::text)
                                        THEN jsonb_set(c.elem, '{value}', to_jsonb(v_tag_id::text), false)
                                        WHEN jsonb_typeof(c.elem) = 'object'
                                         AND c.elem->>'field' IN ('has_tag', 'tags')
                                         AND jsonb_typeof(c.elem->'value') = 'string'
                                         AND c.elem->>'value' = v_losing_name
                                        THEN jsonb_set(c.elem, '{value}', to_jsonb(v_winner_name), false)
                                        WHEN jsonb_typeof(c.elem) = 'object'
                                         AND c.elem->>'field' IN ('has_tag', 'tags')
                                         AND jsonb_typeof(c.elem->'value') = 'array'
                                        THEN jsonb_set(
                                            c.elem,
                                            '{value}',
                                            COALESCE((
                                                SELECT jsonb_agg(
                                                    CASE
                                                        WHEN jsonb_typeof(ve.val) = 'string'
                                                         AND lower(btrim(ve.val #>> '{}')) = lower(v_losing_id::text)
                                                        THEN to_jsonb(v_tag_id::text)
                                                        WHEN jsonb_typeof(ve.val) = 'string'
                                                         AND (ve.val #>> '{}') = v_losing_name
                                                        THEN to_jsonb(v_winner_name)
                                                        ELSE ve.val
                                                    END
                                                    ORDER BY ve.ord
                                                )
                                                FROM jsonb_array_elements(c.elem->'value') WITH ORDINALITY AS ve(val, ord)
                                            ), '[]'::jsonb),
                                            false
                                        )
                                        ELSE c.elem
                                    END
                                    ORDER BY c.ord
                                )
                                FROM jsonb_array_elements(ar.conditions) WITH ORDINALITY AS c(elem, ord)
                            ), '[]'::jsonb)
                            ELSE ar.conditions
                        END,
                        condition_groups = CASE
                            WHEN jsonb_typeof(ar.condition_groups) = 'array' THEN COALESCE((
                                SELECT jsonb_agg(
                                    CASE
                                        WHEN jsonb_typeof(g.elem) = 'object'
                                         AND jsonb_typeof(g.elem->'conditions') = 'array'
                                        THEN jsonb_set(
                                            g.elem,
                                            '{conditions}',
                                            COALESCE((
                                                SELECT jsonb_agg(
                                                    CASE
                                                        WHEN jsonb_typeof(c.elem) = 'object'
                                                         AND c.elem->>'field' IN ('has_tag', 'tags')
                                                         AND jsonb_typeof(c.elem->'value') = 'string'
                                                         AND lower(btrim(c.elem->>'value')) = lower(v_losing_id::text)
                                                        THEN jsonb_set(c.elem, '{value}', to_jsonb(v_tag_id::text), false)
                                                        WHEN jsonb_typeof(c.elem) = 'object'
                                                         AND c.elem->>'field' IN ('has_tag', 'tags')
                                                         AND jsonb_typeof(c.elem->'value') = 'string'
                                                         AND c.elem->>'value' = v_losing_name
                                                        THEN jsonb_set(c.elem, '{value}', to_jsonb(v_winner_name), false)
                                                        WHEN jsonb_typeof(c.elem) = 'object'
                                                         AND c.elem->>'field' IN ('has_tag', 'tags')
                                                         AND jsonb_typeof(c.elem->'value') = 'array'
                                                        THEN jsonb_set(
                                                            c.elem,
                                                            '{value}',
                                                            COALESCE((
                                                                SELECT jsonb_agg(
                                                                    CASE
                                                                        WHEN jsonb_typeof(ve.val) = 'string'
                                                                         AND lower(btrim(ve.val #>> '{}')) = lower(v_losing_id::text)
                                                                        THEN to_jsonb(v_tag_id::text)
                                                                        WHEN jsonb_typeof(ve.val) = 'string'
                                                                         AND (ve.val #>> '{}') = v_losing_name
                                                                        THEN to_jsonb(v_winner_name)
                                                                        ELSE ve.val
                                                                    END
                                                                    ORDER BY ve.ord
                                                                )
                                                                FROM jsonb_array_elements(c.elem->'value') WITH ORDINALITY AS ve(val, ord)
                                                            ), '[]'::jsonb),
                                                            false
                                                        )
                                                        ELSE c.elem
                                                    END
                                                    ORDER BY c.ord
                                                )
                                                FROM jsonb_array_elements(g.elem->'conditions') WITH ORDINALITY AS c(elem, ord)
                                            ), '[]'::jsonb),
                                            false
                                        )
                                        ELSE g.elem
                                    END
                                    ORDER BY g.ord
                                )
                                FROM jsonb_array_elements(ar.condition_groups) WITH ORDINALITY AS g(elem, ord)
                            ), '[]'::jsonb)
                            ELSE ar.condition_groups
                        END,
                        branches = CASE
                            WHEN jsonb_typeof(ar.branches) = 'array' THEN COALESCE((
                                SELECT jsonb_agg(
                                    CASE
                                        WHEN jsonb_typeof(b.elem) = 'object' THEN
                                            (CASE
                                                WHEN jsonb_typeof(b.elem->'condition_groups') = 'array' THEN
                                                    jsonb_set(
                                                        CASE
                                                            WHEN jsonb_typeof(b.elem->'actions') = 'array' THEN
                                                                jsonb_set(
                                                                    b.elem,
                                                                    '{actions}',
                                                                    COALESCE((
                                                                        SELECT jsonb_agg(
                                                                            CASE
                                                                                WHEN jsonb_typeof(a.elem) = 'object'
                                                                                 AND a.elem->>'action' IN ('add_tag', 'remove_tag')
                                                                                 AND jsonb_typeof(a.elem->'params') = 'object'
                                                                                 AND lower(COALESCE(a.elem->'params'->>'tag_id', '')) = lower(v_losing_id::text)
                                                                                THEN jsonb_set(a.elem, '{params,tag_id}', to_jsonb(v_tag_id::text), false)
                                                                                ELSE a.elem
                                                                            END
                                                                            ORDER BY a.ord
                                                                        )
                                                                        FROM jsonb_array_elements(b.elem->'actions') WITH ORDINALITY AS a(elem, ord)
                                                                    ), '[]'::jsonb),
                                                                    false
                                                                )
                                                            ELSE b.elem
                                                        END,
                                                        '{condition_groups}',
                                                        COALESCE((
                                                            SELECT jsonb_agg(
                                                                CASE
                                                                    WHEN jsonb_typeof(g.elem) = 'object'
                                                                     AND jsonb_typeof(g.elem->'conditions') = 'array'
                                                                    THEN jsonb_set(
                                                                        g.elem,
                                                                        '{conditions}',
                                                                        COALESCE((
                                                                            SELECT jsonb_agg(
                                                                                CASE
                                                                                    WHEN jsonb_typeof(c.elem) = 'object'
                                                                                     AND c.elem->>'field' IN ('has_tag', 'tags')
                                                                                     AND jsonb_typeof(c.elem->'value') = 'string'
                                                                                     AND lower(btrim(c.elem->>'value')) = lower(v_losing_id::text)
                                                                                    THEN jsonb_set(c.elem, '{value}', to_jsonb(v_tag_id::text), false)
                                                                                    WHEN jsonb_typeof(c.elem) = 'object'
                                                                                     AND c.elem->>'field' IN ('has_tag', 'tags')
                                                                                     AND jsonb_typeof(c.elem->'value') = 'string'
                                                                                     AND c.elem->>'value' = v_losing_name
                                                                                    THEN jsonb_set(c.elem, '{value}', to_jsonb(v_winner_name), false)
                                                                                    WHEN jsonb_typeof(c.elem) = 'object'
                                                                                     AND c.elem->>'field' IN ('has_tag', 'tags')
                                                                                     AND jsonb_typeof(c.elem->'value') = 'array'
                                                                                    THEN jsonb_set(
                                                                                        c.elem,
                                                                                        '{value}',
                                                                                        COALESCE((
                                                                                            SELECT jsonb_agg(
                                                                                                CASE
                                                                                                    WHEN jsonb_typeof(ve.val) = 'string'
                                                                                                     AND lower(btrim(ve.val #>> '{}')) = lower(v_losing_id::text)
                                                                                                    THEN to_jsonb(v_tag_id::text)
                                                                                                    WHEN jsonb_typeof(ve.val) = 'string'
                                                                                                     AND (ve.val #>> '{}') = v_losing_name
                                                                                                    THEN to_jsonb(v_winner_name)
                                                                                                    ELSE ve.val
                                                                                                END
                                                                                                ORDER BY ve.ord
                                                                                            )
                                                                                            FROM jsonb_array_elements(c.elem->'value') WITH ORDINALITY AS ve(val, ord)
                                                                                        ), '[]'::jsonb),
                                                                                        false
                                                                                    )
                                                                                    ELSE c.elem
                                                                                END
                                                                                ORDER BY c.ord
                                                                            )
                                                                            FROM jsonb_array_elements(g.elem->'conditions') WITH ORDINALITY AS c(elem, ord)
                                                                        ), '[]'::jsonb),
                                                                        false
                                                                    )
                                                                    ELSE g.elem
                                                                END
                                                                ORDER BY g.ord
                                                            )
                                                            FROM jsonb_array_elements(b.elem->'condition_groups') WITH ORDINALITY AS g(elem, ord)
                                                        ), '[]'::jsonb),
                                                        false
                                                    )
                                                WHEN jsonb_typeof(b.elem->'actions') = 'array' THEN
                                                    jsonb_set(
                                                        b.elem,
                                                        '{actions}',
                                                        COALESCE((
                                                            SELECT jsonb_agg(
                                                                CASE
                                                                    WHEN jsonb_typeof(a.elem) = 'object'
                                                                     AND a.elem->>'action' IN ('add_tag', 'remove_tag')
                                                                     AND jsonb_typeof(a.elem->'params') = 'object'
                                                                     AND lower(COALESCE(a.elem->'params'->>'tag_id', '')) = lower(v_losing_id::text)
                                                                    THEN jsonb_set(a.elem, '{params,tag_id}', to_jsonb(v_tag_id::text), false)
                                                                    ELSE a.elem
                                                                END
                                                                ORDER BY a.ord
                                                            )
                                                            FROM jsonb_array_elements(b.elem->'actions') WITH ORDINALITY AS a(elem, ord)
                                                        ), '[]'::jsonb),
                                                        false
                                                    )
                                                ELSE b.elem
                                            END)
                                        ELSE b.elem
                                    END
                                    ORDER BY b.ord
                                )
                                FROM jsonb_array_elements(ar.branches) WITH ORDINALITY AS b(elem, ord)
                            ), '[]'::jsonb)
                            ELSE ar.branches
                        END
                    WHERE ar.user_id = v_uid;

                    IF NOT EXISTS (SELECT 1 FROM tag_zones WHERE tag_id = v_losing_id) THEN
                        -- All references now point at the coded winner. Retire only
                        -- this uncoded duplicate before the protected delete.
                        UPDATE tags SET is_system = false
                        WHERE id = v_losing_id AND user_id = v_uid
                          AND is_system AND system_code IS NULL;
                        DELETE FROM tags WHERE id = v_losing_id AND user_id = v_uid;
                    END IF;
                END LOOP;

                -- Drop any removal record on the promoted winner that contradicts a
                -- positive assignment consolidated from another variant in the loop above.
                DELETE FROM activity_tag_removals atr
                WHERE atr.tag_id = v_tag_id
                  AND EXISTS (
                      SELECT 1 FROM activity_tags atg
                      WHERE atg.activity_id = atr.activity_id AND atg.tag_id = v_tag_id
                  );

                PERFORM set_config('skadia.tag_rename_in_progress', v_prev_rename, true);
            END IF;

            -- Recompute tags.has_automation using structured, jsonb_typeof-guarded SQL.
            UPDATE tags t
            SET has_automation = EXISTS (
                SELECT 1
                FROM automation_rules ar
                WHERE ar.user_id = t.user_id
                  AND ar.is_active = true
                  AND (
                      (
                          ar.is_system = true
                          AND (
                              (t.system_code = 'is_electric' AND ar.system_type = 'electric_sync')
                              OR (t.system_code = 'is_indoor' AND ar.system_type = 'indoor_sync')
                              OR (t.system_code = 'is_virtual' AND ar.system_type = 'virtual_sync')
                          )
                      )
                      OR EXISTS (
                          SELECT 1
                          FROM (
                              SELECT elem
                              FROM jsonb_array_elements(
                                  CASE
                                      WHEN jsonb_typeof(ar.branches) = 'array' AND jsonb_array_length(ar.branches) > 0 THEN '[]'::jsonb
                                      WHEN jsonb_typeof(ar.actions) = 'array' THEN ar.actions
                                      ELSE '[]'::jsonb
                                  END
                              ) AS elem
                              UNION ALL
                              SELECT act_elem AS elem
                              FROM jsonb_array_elements(
                                  CASE
                                      WHEN jsonb_typeof(ar.branches) = 'array' AND jsonb_array_length(ar.branches) > 0 THEN ar.branches
                                      ELSE '[]'::jsonb
                                  END
                              ) AS br
                              CROSS JOIN LATERAL jsonb_array_elements(
                                  CASE
                                      WHEN jsonb_typeof(br) = 'object' AND jsonb_typeof(br->'actions') = 'array' THEN br->'actions'
                                      ELSE '[]'::jsonb
                                  END
                              ) AS act_elem
                          ) AS eff_actions
                          WHERE jsonb_typeof(eff_actions.elem) = 'object'
                            AND jsonb_typeof(eff_actions.elem->'params') = 'object'
                            AND (
                                (
                                    eff_actions.elem->>'action' = 'add_tag'
                                    AND lower(COALESCE(eff_actions.elem->'params'->>'tag_id', '')) = lower(t.id::text)
                                )
                                OR (
                                    t.system_code = 'is_commute'
                                    AND (
                                        (
                                            eff_actions.elem->>'action' = 'set_commute'
                                            AND (
                                                eff_actions.elem->'params'->'commute' = 'true'::jsonb
                                                OR (NOT (eff_actions.elem->'params' ? 'commute') AND eff_actions.elem->'params'->'value' = 'true'::jsonb)
                                            )
                                        )
                                        OR (
                                            eff_actions.elem->>'action' = 'set_field'
                                            AND eff_actions.elem->'params'->>'field' = 'is_commute'
                                            AND eff_actions.elem->'params'->'value' = 'true'::jsonb
                                        )
                                    )
                                )
                                OR (
                                    t.system_code = 'is_indoor'
                                    AND (
                                        (
                                            eff_actions.elem->>'action' = 'set_indoor'
                                            AND (
                                                eff_actions.elem->'params'->'indoor' = 'true'::jsonb
                                                OR (NOT (eff_actions.elem->'params' ? 'indoor') AND eff_actions.elem->'params'->'value' = 'true'::jsonb)
                                            )
                                        )
                                        OR (
                                            eff_actions.elem->>'action' = 'set_field'
                                            AND eff_actions.elem->'params'->>'field' = 'is_indoor'
                                            AND eff_actions.elem->'params'->'value' = 'true'::jsonb
                                        )
                                    )
                                )
                                OR (
                                    t.system_code = 'is_electric'
                                    AND (
                                        (
                                            eff_actions.elem->>'action' = 'set_electric'
                                            AND (
                                                eff_actions.elem->'params'->'electric' = 'true'::jsonb
                                                OR (NOT (eff_actions.elem->'params' ? 'electric') AND eff_actions.elem->'params'->'value' = 'true'::jsonb)
                                            )
                                        )
                                        OR (
                                            eff_actions.elem->>'action' = 'set_field'
                                            AND eff_actions.elem->'params'->>'field' = 'is_electric'
                                            AND eff_actions.elem->'params'->'value' = 'true'::jsonb
                                        )
                                    )
                                )
                                OR (
                                    t.system_code = 'is_virtual'
                                    AND (
                                        (
                                            eff_actions.elem->>'action' = 'set_virtual'
                                            AND (
                                                eff_actions.elem->'params'->'virtual' = 'true'::jsonb
                                                OR (NOT (eff_actions.elem->'params' ? 'virtual') AND eff_actions.elem->'params'->'value' = 'true'::jsonb)
                                            )
                                        )
                                        OR (
                                            eff_actions.elem->>'action' = 'set_field'
                                            AND eff_actions.elem->'params'->>'field' = 'is_virtual'
                                            AND eff_actions.elem->'params'->'value' = 'true'::jsonb
                                        )
                                    )
                                )
                            )
                      )
                  )
            )
            WHERE t.user_id = v_uid;
        END LOOP;
    EXCEPTION WHEN OTHERS THEN
        PERFORM set_config('skadia.tag_rename_in_progress', v_prev_rename, true);
        PERFORM set_config('app.current_user_id', v_prev_uid, true);
        RAISE;
    END;

    PERFORM set_config('skadia.tag_rename_in_progress', v_prev_rename, true);
    PERFORM set_config('app.current_user_id', v_prev_uid, true);
END $$;

-- 4. Table-wide data normalizations (no FORCE RLS dependency).
-- 4a. Materialize AMRAP / EMOM orphans from activities.tags into tags + activity_tags
--     using automated 'enrichment' provenance so user removals are recorded in
--     activity_tag_removals and respected by subsequent enrichment runs.
INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
SELECT DISTINCT a.user_id, v.tag_name, '#6366F1', '#FFFFFF', 'custom', false, false
FROM activities a
CROSS JOIN (VALUES ('AMRAP'), ('EMOM')) AS v(tag_name)
WHERE v.tag_name = ANY(COALESCE(a.tags, ARRAY[]::text[]))
ON CONFLICT (user_id, name) DO NOTHING;

INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
SELECT a.id, t.id, 'enrichment'
FROM activities a
JOIN tags t ON t.user_id = a.user_id AND t.name IN ('AMRAP', 'EMOM')
WHERE t.name = ANY(COALESCE(a.tags, ARRAY[]::text[]))
  AND NOT EXISTS (
      SELECT 1 FROM activity_tag_removals atr
      WHERE atr.activity_id = a.id AND atr.tag_id = t.id
  )
ON CONFLICT (activity_id, tag_id) DO NOTHING;

-- 4b. Normalize Intervalltraining ownership (single owner: recommended rule).
UPDATE activity_tags atg
SET assigned_by = 'rule'
FROM tags t
WHERE atg.tag_id = t.id
  AND t.name = 'Intervalltraining'
  AND t.is_system = false
  AND atg.assigned_by = 'auto';

UPDATE tags
SET is_auto = false
WHERE name = 'Intervalltraining'
  AND is_system = false
  AND is_auto = true;

-- 4c. Enforce is_virtual => exclude_from_heatmap invariant on existing rows and
--     remove stale heatmap materializations + Terra Incognita caches for affected
--     virtual activities.
WITH updated_virtual AS (
    UPDATE activities
    SET exclude_from_heatmap = true
    WHERE is_virtual = true
      AND COALESCE(exclude_from_heatmap, false) = false
    RETURNING id, user_id
),
stale_virtual AS (
    SELECT id, user_id FROM updated_virtual
    UNION
    SELECT a.id, a.user_id
    FROM activities a
    WHERE a.is_virtual = true
      AND (
          EXISTS (SELECT 1 FROM heatmap_lines hl WHERE hl.activity_id = a.id)
          OR EXISTS (SELECT 1 FROM heatmap_points hp WHERE hp.activity_id = a.id)
      )
),
del_lines AS (
    DELETE FROM heatmap_lines hl
    USING stale_virtual sv
    WHERE hl.activity_id = sv.id
    RETURNING sv.user_id
),
del_points AS (
    DELETE FROM heatmap_points hp
    USING stale_virtual sv
    WHERE hp.activity_id = sv.id
    RETURNING sv.user_id
),
affected_users AS (
    SELECT DISTINCT user_id::text AS uid FROM updated_virtual
    UNION
    SELECT DISTINCT user_id::text AS uid FROM del_lines
    UNION
    SELECT DISTINCT user_id::text AS uid FROM del_points
)
DELETE FROM terra_incognita_cache tic
USING affected_users au
WHERE tic.user_id = au.uid;

-- 4d. One-time activity_count reconciliation across all tags.
UPDATE tags t
SET activity_count = (
    SELECT COUNT(DISTINCT atg.activity_id)
    FROM activity_tags atg
    WHERE atg.tag_id = t.id
);

-- 5. Trigger consolidation.

-- 5a. Activity count trigger on activity_tags (INSERT, UPDATE OF tag_id, DELETE; skip-gated).
--     Locks target tag row(s) FOR NO KEY UPDATE in a separate statement BEFORE
--     recounting so READ COMMITTED recount queries always execute under a fresh
--     post-lock snapshot without conflicting with FK FOR KEY SHARE locks acquired
--     by concurrent INSERT/UPDATE statements on activity_tags.
CREATE OR REPLACE FUNCTION trg_update_tag_activity_count()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_skip BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_lo UUID;
    v_hi UUID;
BEGIN
    IF v_skip THEN
        RETURN NULL;
    END IF;

    IF TG_OP = 'INSERT' THEN
        PERFORM 1 FROM tags WHERE id = NEW.tag_id FOR NO KEY UPDATE;

        UPDATE tags
        SET activity_count = (
            SELECT COUNT(DISTINCT activity_id)
            FROM activity_tags
            WHERE tag_id = NEW.tag_id
        )
        WHERE id = NEW.tag_id;
    ELSIF TG_OP = 'DELETE' THEN
        PERFORM 1 FROM tags WHERE id = OLD.tag_id FOR NO KEY UPDATE;

        UPDATE tags
        SET activity_count = (
            SELECT COUNT(DISTINCT activity_id)
            FROM activity_tags
            WHERE tag_id = OLD.tag_id
        )
        WHERE id = OLD.tag_id;
    ELSIF TG_OP = 'UPDATE' AND OLD.tag_id IS DISTINCT FROM NEW.tag_id THEN
        IF OLD.tag_id < NEW.tag_id THEN
            v_lo := OLD.tag_id;
            v_hi := NEW.tag_id;
        ELSE
            v_lo := NEW.tag_id;
            v_hi := OLD.tag_id;
        END IF;

        PERFORM 1 FROM tags WHERE id IN (v_lo, v_hi) ORDER BY id FOR NO KEY UPDATE;

        UPDATE tags
        SET activity_count = (
            SELECT COUNT(DISTINCT activity_id)
            FROM activity_tags
            WHERE tag_id = v_lo
        )
        WHERE id = v_lo;

        UPDATE tags
        SET activity_count = (
            SELECT COUNT(DISTINCT activity_id)
            FROM activity_tags
            WHERE tag_id = v_hi
        )
        WHERE id = v_hi;
    END IF;

    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trg_activity_tags_after_delete ON activity_tags;
CREATE TRIGGER trg_activity_tags_after_delete
    AFTER DELETE ON activity_tags
    FOR EACH ROW
    EXECUTE FUNCTION trg_update_tag_activity_count();

DROP TRIGGER IF EXISTS trg_activity_tags_after_insert ON activity_tags;
CREATE TRIGGER trg_activity_tags_after_insert
    AFTER INSERT ON activity_tags
    FOR EACH ROW
    EXECUTE FUNCTION trg_update_tag_activity_count();

DROP TRIGGER IF EXISTS trg_activity_tags_after_update_tag_id ON activity_tags;
CREATE TRIGGER trg_activity_tags_after_update_tag_id
    AFTER UPDATE OF tag_id ON activity_tags
    FOR EACH ROW
    EXECUTE FUNCTION trg_update_tag_activity_count();

-- 5b. BEFORE INSERT OR UPDATE ON activities (no OF clause): pure row coherence
--     for all 4 system modifiers via system_code + unconditional virtual heatmap invariant.
--     Acquires NO locks on tags (zero FOR SHARE -> FOR UPDATE lock upgrades, zero
--     tag contention on unrelated activity updates, and preserves global
--     activities -> tags lock order).
CREATE OR REPLACE FUNCTION sync_system_flags_and_tags() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_rename_in_progress BOOLEAN := COALESCE(current_setting('skadia.tag_rename_in_progress', true), 'false') = 'true';
    v_rec RECORD;
    v_indoor_name   TEXT;
    v_commute_name  TEXT;
    v_virtual_name  TEXT;
    v_electric_name TEXT;
    v_indoor_was    BOOLEAN;
    v_indoor_now    BOOLEAN;
    v_commute_was   BOOLEAN;
    v_commute_now   BOOLEAN;
    v_virtual_was   BOOLEAN;
    v_virtual_now   BOOLEAN;
    v_electric_was  BOOLEAN;
    v_electric_now  BOOLEAN;
BEGIN
    -- Unconditional domain invariant (even under skip_system_modifier_tag_sync).
    IF COALESCE(NEW.is_virtual, false) THEN
        NEW.exclude_from_heatmap := true;
    END IF;

    IF v_rename_in_progress THEN
        RETURN NEW;
    END IF;

    -- Fast path: skip tag lookup completely when no modifier-relevant column
    -- is populated (INSERT) or modified (UPDATE).
    IF TG_OP = 'INSERT' THEN
        IF NOT COALESCE(NEW.is_indoor, false)
           AND NOT COALESCE(NEW.is_commute, false)
           AND NOT COALESCE(NEW.is_virtual, false)
           AND NOT (NEW.sport_type = 'cycling' AND COALESCE(NEW.is_electric, false))
           AND COALESCE(cardinality(NEW.tags), 0) = 0
        THEN
            RETURN NEW;
        END IF;
    ELSE
        IF NEW.tags IS NOT DISTINCT FROM OLD.tags
           AND NEW.is_indoor IS NOT DISTINCT FROM OLD.is_indoor
           AND NEW.is_commute IS NOT DISTINCT FROM OLD.is_commute
           AND NEW.is_virtual IS NOT DISTINCT FROM OLD.is_virtual
           AND NEW.is_electric IS NOT DISTINCT FROM OLD.is_electric
           AND NEW.sport_type IS NOT DISTINCT FROM OLD.sport_type
        THEN
            RETURN NEW;
        END IF;
    END IF;

    -- Unlocked read of live modifier system tag names; exclusive row locking
    -- happens strictly in AFTER (sync_system_modifier_junctions) after the
    -- activities row lock is held and only when modifier state changes.
    FOR v_rec IN
        SELECT system_code, name
        FROM tags
        WHERE user_id = NEW.user_id
          AND is_system IS TRUE
          AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
        ORDER BY id
    LOOP
        CASE v_rec.system_code
            WHEN 'is_indoor'   THEN v_indoor_name   := v_rec.name;
            WHEN 'is_commute'  THEN v_commute_name  := v_rec.name;
            WHEN 'is_virtual'  THEN v_virtual_name  := v_rec.name;
            WHEN 'is_electric' THEN v_electric_name := v_rec.name;
        END CASE;
    END LOOP;

    IF TG_OP = 'INSERT' THEN
        -- Direction A (inbound tags TEXT[] -> modifier flags; always runs).
        IF NEW.tags IS NOT NULL THEN
            IF v_indoor_name IS NOT NULL THEN
                NEW.is_indoor := COALESCE(NEW.is_indoor, false) OR (v_indoor_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[])));
            END IF;
            IF v_commute_name IS NOT NULL THEN
                NEW.is_commute := COALESCE(NEW.is_commute, false) OR (v_commute_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[])));
            END IF;
            IF v_virtual_name IS NOT NULL THEN
                NEW.is_virtual := COALESCE(NEW.is_virtual, false) OR (v_virtual_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[])));
            END IF;
            IF v_electric_name IS NOT NULL THEN
                IF NEW.sport_type = 'cycling' THEN
                    NEW.is_electric := COALESCE(NEW.is_electric, false) OR (v_electric_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[])));
                ELSIF v_electric_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[])) THEN
                    NEW.tags := array_remove(NEW.tags, v_electric_name);
                END IF;
            END IF;
        END IF;

        -- Re-assert virtual heatmap invariant if Direction A flipped is_virtual to true.
        IF COALESCE(NEW.is_virtual, false) THEN
            NEW.exclude_from_heatmap := true;
        END IF;

        -- Direction B (outbound flags -> tags TEXT[]; gated on NOT skip).
        IF NOT v_skip_outbound THEN
            IF v_indoor_name IS NOT NULL AND COALESCE(NEW.is_indoor, false)
               AND NOT (v_indoor_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]))) THEN
                NEW.tags := array_append(COALESCE(NEW.tags, ARRAY[]::text[]), v_indoor_name);
            END IF;
            IF v_commute_name IS NOT NULL AND COALESCE(NEW.is_commute, false)
               AND NOT (v_commute_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]))) THEN
                NEW.tags := array_append(COALESCE(NEW.tags, ARRAY[]::text[]), v_commute_name);
            END IF;
            IF v_virtual_name IS NOT NULL AND COALESCE(NEW.is_virtual, false)
               AND NOT (v_virtual_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]))) THEN
                NEW.tags := array_append(COALESCE(NEW.tags, ARRAY[]::text[]), v_virtual_name);
            END IF;
            IF v_electric_name IS NOT NULL THEN
                IF NEW.sport_type = 'cycling' AND COALESCE(NEW.is_electric, false)
                   AND NOT (v_electric_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]))) THEN
                    NEW.tags := array_append(COALESCE(NEW.tags, ARRAY[]::text[]), v_electric_name);
                ELSIF NEW.sport_type <> 'cycling' AND v_electric_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[])) THEN
                    NEW.tags := array_remove(NEW.tags, v_electric_name);
                END IF;
            END IF;
        END IF;

        RETURN NEW;
    END IF;

    -- UPDATE Direction A (inbound tags TEXT[] -> modifier flags; always runs).
    IF NEW.tags IS DISTINCT FROM OLD.tags THEN
        IF v_indoor_name IS NOT NULL THEN
            v_indoor_was := v_indoor_name = ANY(COALESCE(OLD.tags, ARRAY[]::text[]));
            v_indoor_now := v_indoor_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]));
            IF v_indoor_was IS DISTINCT FROM v_indoor_now THEN
                NEW.is_indoor := v_indoor_now;
            END IF;
        END IF;

        IF v_commute_name IS NOT NULL THEN
            v_commute_was := v_commute_name = ANY(COALESCE(OLD.tags, ARRAY[]::text[]));
            v_commute_now := v_commute_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]));
            IF v_commute_was IS DISTINCT FROM v_commute_now THEN
                NEW.is_commute := v_commute_now;
            END IF;
        END IF;

        IF v_virtual_name IS NOT NULL THEN
            v_virtual_was := v_virtual_name = ANY(COALESCE(OLD.tags, ARRAY[]::text[]));
            v_virtual_now := v_virtual_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]));
            IF v_virtual_was IS DISTINCT FROM v_virtual_now THEN
                NEW.is_virtual := v_virtual_now;
            END IF;
        END IF;

        IF v_electric_name IS NOT NULL AND NEW.sport_type = 'cycling' THEN
            v_electric_was := v_electric_name = ANY(COALESCE(OLD.tags, ARRAY[]::text[]));
            v_electric_now := v_electric_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]));
            IF v_electric_was IS DISTINCT FROM v_electric_now THEN
                NEW.is_electric := v_electric_now;
            END IF;
        END IF;
    END IF;

    -- Re-assert virtual heatmap invariant after Direction A.
    IF COALESCE(NEW.is_virtual, false) THEN
        NEW.exclude_from_heatmap := true;
    END IF;

    IF v_skip_outbound THEN
        RETURN NEW;
    END IF;

    -- UPDATE Direction B (outbound flags -> tags TEXT[]; pure row coherence,
    -- gated per-slot on IS DISTINCT FROM so unrelated updates never auto-heal
    -- corrupt pre-existing rows).
    IF v_indoor_name IS NOT NULL AND NEW.is_indoor IS DISTINCT FROM OLD.is_indoor THEN
        IF COALESCE(NEW.is_indoor, false) THEN
            IF NOT (v_indoor_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]))) THEN
                NEW.tags := array_append(COALESCE(NEW.tags, ARRAY[]::text[]), v_indoor_name);
            END IF;
        ELSIF v_indoor_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[])) THEN
            NEW.tags := array_remove(NEW.tags, v_indoor_name);
        END IF;
    END IF;

    IF v_commute_name IS NOT NULL AND NEW.is_commute IS DISTINCT FROM OLD.is_commute THEN
        IF COALESCE(NEW.is_commute, false) THEN
            IF NOT (v_commute_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]))) THEN
                NEW.tags := array_append(COALESCE(NEW.tags, ARRAY[]::text[]), v_commute_name);
            END IF;
        ELSIF v_commute_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[])) THEN
            NEW.tags := array_remove(NEW.tags, v_commute_name);
        END IF;
    END IF;

    IF v_virtual_name IS NOT NULL AND NEW.is_virtual IS DISTINCT FROM OLD.is_virtual THEN
        IF COALESCE(NEW.is_virtual, false) THEN
            IF NOT (v_virtual_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]))) THEN
                NEW.tags := array_append(COALESCE(NEW.tags, ARRAY[]::text[]), v_virtual_name);
            END IF;
        ELSIF v_virtual_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[])) THEN
            NEW.tags := array_remove(NEW.tags, v_virtual_name);
        END IF;
    END IF;

    IF v_electric_name IS NOT NULL
       AND (
           NEW.is_electric IS DISTINCT FROM OLD.is_electric
           OR NEW.sport_type IS DISTINCT FROM OLD.sport_type
           OR (NEW.tags IS DISTINCT FROM OLD.tags AND NEW.sport_type <> 'cycling')
       )
    THEN
        IF NEW.sport_type = 'cycling' AND COALESCE(NEW.is_electric, false) THEN
            IF NOT (v_electric_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[]))) THEN
                NEW.tags := array_append(COALESCE(NEW.tags, ARRAY[]::text[]), v_electric_name);
            END IF;
        ELSIF v_electric_name = ANY(COALESCE(NEW.tags, ARRAY[]::text[])) THEN
            NEW.tags := array_remove(NEW.tags, v_electric_name);
        END IF;
    END IF;

    RETURN NEW;
END;
$$;

-- 5c. AFTER INSERT OR UPDATE ON activities (no OF clause): single junction sync
--     for all 4 system modifiers. Runs AFTER the activities row is locked and
--     written, so lock order is strictly activities -> tags (sorted by id),
--     prevent_virtual_tag_removal sees NEW.is_virtual = false, and Direction-A
--     updates reconcile junctions without FOR SHARE -> FOR UPDATE lock upgrades.
CREATE OR REPLACE FUNCTION sync_system_modifier_junctions() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_rename_in_progress BOOLEAN := COALESCE(current_setting('skadia.tag_rename_in_progress', true), 'false') = 'true';
    v_indoor_changed   BOOLEAN;
    v_commute_changed  BOOLEAN;
    v_virtual_changed  BOOLEAN;
    v_electric_changed BOOLEAN;
    v_rec RECORD;
    v_slot_changed BOOLEAN;
    v_want BOOLEAN;
BEGIN
    IF v_skip_outbound OR v_rename_in_progress THEN
        RETURN NULL;
    END IF;

    IF TG_OP = 'INSERT' THEN
        v_indoor_changed   := COALESCE(NEW.is_indoor, false);
        v_commute_changed  := COALESCE(NEW.is_commute, false);
        v_virtual_changed  := COALESCE(NEW.is_virtual, false);
        v_electric_changed := (NEW.sport_type = 'cycling' AND COALESCE(NEW.is_electric, false));
    ELSE
        v_indoor_changed   := NEW.is_indoor IS DISTINCT FROM OLD.is_indoor;
        v_commute_changed  := NEW.is_commute IS DISTINCT FROM OLD.is_commute;
        v_virtual_changed  := NEW.is_virtual IS DISTINCT FROM OLD.is_virtual;
        v_electric_changed := (
            NEW.is_electric IS DISTINCT FROM OLD.is_electric
            OR (
                NEW.sport_type IS DISTINCT FROM OLD.sport_type
                AND (OLD.sport_type = 'cycling' OR NEW.sport_type = 'cycling')
            )
        );
    END IF;

    IF NOT v_indoor_changed AND NOT v_commute_changed AND NOT v_virtual_changed AND NOT v_electric_changed THEN
        RETURN NULL;
    END IF;

    -- Acquire FOR NO KEY UPDATE directly in deterministic tags.id order (compatible
    -- with FK FOR KEY SHARE from concurrent activity_tags inserts, mutually exclusive
    -- with concurrent modifier/count/rename writes, no FOR SHARE -> FOR UPDATE upgrade).
    PERFORM 1
    FROM tags
    WHERE user_id = NEW.user_id
      AND is_system IS TRUE
      AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
    ORDER BY id
    FOR NO KEY UPDATE;

    FOR v_rec IN
        SELECT id, system_code
        FROM tags
        WHERE user_id = NEW.user_id
          AND is_system IS TRUE
          AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
        ORDER BY id
    LOOP
        CASE v_rec.system_code
            WHEN 'is_indoor' THEN
                v_slot_changed := v_indoor_changed;
                v_want := COALESCE(NEW.is_indoor, false);
            WHEN 'is_commute' THEN
                v_slot_changed := v_commute_changed;
                v_want := COALESCE(NEW.is_commute, false);
            WHEN 'is_virtual' THEN
                v_slot_changed := v_virtual_changed;
                v_want := COALESCE(NEW.is_virtual, false);
            WHEN 'is_electric' THEN
                v_slot_changed := v_electric_changed;
                v_want := (NEW.sport_type = 'cycling' AND COALESCE(NEW.is_electric, false));
            ELSE
                v_slot_changed := false;
                v_want := false;
        END CASE;

        IF NOT v_slot_changed THEN
            CONTINUE;
        END IF;

        IF v_want THEN
            INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
            VALUES (
                NEW.id,
                v_rec.id,
                CASE WHEN v_rec.system_code = 'is_virtual' THEN 'system' ELSE 'trigger' END
            )
            ON CONFLICT (activity_id, tag_id) DO NOTHING;
        ELSIF TG_OP = 'UPDATE' THEN
            DELETE FROM activity_tags
            WHERE activity_id = NEW.id AND tag_id = v_rec.id;
        END IF;
    END LOOP;

    RETURN NULL;
END;
$$;

-- Replace activities triggers: drop legacy virtual + insert-junction triggers and
-- re-attach the two unified triggers without OF clauses.
DROP TRIGGER IF EXISTS trg_sync_virtual_tag ON activities;
DROP TRIGGER IF EXISTS trg_sync_virtual_tag_insert ON activities;
DROP TRIGGER IF EXISTS trg_sync_virtual_tag_insert_junction ON activities;
DROP TRIGGER IF EXISTS trg_sync_system_flags_and_tags_insert_junction ON activities;

DROP FUNCTION IF EXISTS sync_virtual_tag();
DROP FUNCTION IF EXISTS sync_virtual_tag_insert();
DROP FUNCTION IF EXISTS sync_virtual_tag_insert_junction();
DROP FUNCTION IF EXISTS sync_system_flags_and_tags_insert_junction();

DROP TRIGGER IF EXISTS trg_sync_system_flags_and_tags ON activities;
CREATE TRIGGER trg_sync_system_flags_and_tags
    BEFORE INSERT OR UPDATE ON activities
    FOR EACH ROW
    EXECUTE FUNCTION sync_system_flags_and_tags();

DROP TRIGGER IF EXISTS trg_sync_system_modifier_junctions ON activities;
CREATE TRIGGER trg_sync_system_modifier_junctions
    AFTER INSERT OR UPDATE ON activities
    FOR EACH ROW
    EXECUTE FUNCTION sync_system_modifier_junctions();

-- 5d. Virtual tag delete guard using system_code with English diagnostic.
--     A row-level BEFORE DELETE trigger already holds the junction lock.
--     Waiting for a flag writer that needs this junction would deadlock.
--     Take the parent and the full modifier set without waiting, before
--     the count trigger can lock an individual tag.
CREATE OR REPLACE FUNCTION prevent_virtual_tag_removal() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_system_code TEXT;
    v_is_system BOOLEAN;
    v_is_virtual BOOLEAN;
    v_user_id UUID;
BEGIN
    SELECT system_code, is_system, user_id INTO v_system_code, v_is_system, v_user_id
    FROM tags
    WHERE id = OLD.tag_id;

    IF COALESCE(v_is_system, false)
       AND v_system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
    THEN
        IF pg_trigger_depth() = 1 AND NOT v_skip_outbound THEN
            BEGIN
                -- Row-level NOWAIT alone can still queue behind a tag rename
                -- requesting an exclusive table lock on activities.
                LOCK TABLE activities IN ROW EXCLUSIVE MODE NOWAIT;
                SELECT is_virtual INTO v_is_virtual
                FROM activities
                WHERE id = OLD.activity_id AND user_id = v_user_id
                FOR NO KEY UPDATE NOWAIT;

                PERFORM 1 FROM tags
                WHERE user_id = v_user_id AND is_system IS TRUE
                  AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
                ORDER BY id FOR NO KEY UPDATE NOWAIT;
            EXCEPTION WHEN lock_not_available THEN
                RAISE EXCEPTION 'concurrent modifier update, retry the transaction'
                    USING ERRCODE = '40001';
            END;
        ELSIF v_system_code = 'is_virtual' THEN
            SELECT is_virtual INTO v_is_virtual
            FROM activities
            WHERE id = OLD.activity_id;
        END IF;

        IF v_system_code = 'is_virtual' AND COALESCE(v_is_virtual, false) THEN
            RAISE EXCEPTION 'virtual system tag cannot be removed from virtual activities';
        END IF;
    END IF;

    RETURN OLD;
END;
$$;

-- 5e. AFTER DELETE ON activity_tags modifier sync using system_code + live name.
CREATE OR REPLACE FUNCTION sync_system_modifier_tags_on_junction_delete() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_tag_name TEXT;
    v_system_code TEXT;
    v_is_system BOOLEAN;
    v_user_id UUID;
BEGIN
    IF v_skip_outbound THEN
        RETURN NULL;
    END IF;

    IF pg_trigger_depth() > 1 THEN
        RETURN NULL;
    END IF;

    SELECT t.name, t.system_code, t.is_system, t.user_id
    INTO v_tag_name, v_system_code, v_is_system, v_user_id
    FROM tags t
    WHERE t.id = OLD.tag_id;

    IF v_tag_name IS NULL OR NOT COALESCE(v_is_system, false) OR v_system_code IS NULL THEN
        RETURN NULL;
    END IF;

    IF v_system_code = 'is_indoor' THEN
        UPDATE activities
        SET is_indoor = false,
            tags = array_remove(COALESCE(tags, ARRAY[]::text[]), v_tag_name)
        WHERE id = OLD.activity_id AND user_id = v_user_id;
    ELSIF v_system_code = 'is_commute' THEN
        UPDATE activities
        SET is_commute = false,
            tags = array_remove(COALESCE(tags, ARRAY[]::text[]), v_tag_name)
        WHERE id = OLD.activity_id AND user_id = v_user_id;
    ELSIF v_system_code = 'is_virtual' THEN
        UPDATE activities
        SET is_virtual = false,
            tags = array_remove(COALESCE(tags, ARRAY[]::text[]), v_tag_name)
        WHERE id = OLD.activity_id AND user_id = v_user_id;
    ELSIF v_system_code = 'is_electric' THEN
        UPDATE activities
        SET is_electric = CASE WHEN sport_type = 'cycling' THEN false ELSE is_electric END,
            tags = array_remove(COALESCE(tags, ARRAY[]::text[]), v_tag_name)
        WHERE id = OLD.activity_id AND user_id = v_user_id;
    END IF;

    RETURN NULL;
END;
$$;

-- 5f. Tag-rename propagation for ALL tags (system + custom), deduplicating,
--     exception-safe GUC restore, and global activities -> tags lock order.
--     PostgreSQL locks target tags tuples before row-level BEFORE UPDATE triggers
--     fire, so a statement-level BEFORE UPDATE OF name trigger acquires
--     EXCLUSIVE on activities as a fallback for direct SQL renames outside Go.
--     Go's UpdateTag sets skadia.tag_rename_user_locked = 'true' after acquiring
--     LockUserTagAutomationLifecycleTx and row-locking this user's affected
--     activities in ORDER BY id FOR NO KEY UPDATE, avoiding a table-wide lock
--     so renames for one user never block unrelated users' activity updates.
CREATE OR REPLACE FUNCTION lock_activities_before_tag_rename() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_user_locked   BOOLEAN := COALESCE(current_setting('skadia.tag_rename_user_locked', true), 'false') = 'true';
BEGIN
    IF v_skip_outbound OR v_user_locked THEN
        RETURN NULL;
    END IF;

    LOCK TABLE activities IN EXCLUSIVE MODE;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trg_lock_activities_before_tag_rename ON tags;
CREATE TRIGGER trg_lock_activities_before_tag_rename
    BEFORE UPDATE OF name ON tags
    FOR EACH STATEMENT
    EXECUTE FUNCTION lock_activities_before_tag_rename();

CREATE OR REPLACE FUNCTION sync_system_tag_rename_into_activities_tags() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_prev_rename TEXT;
BEGIN
    IF v_skip_outbound THEN
        RETURN NULL;
    END IF;

    IF OLD.name IS NOT DISTINCT FROM NEW.name THEN
        RETURN NULL;
    END IF;

    v_prev_rename := COALESCE(current_setting('skadia.tag_rename_in_progress', true), '');
    PERFORM set_config('skadia.tag_rename_in_progress', 'true', true);
    BEGIN
        PERFORM 1
        FROM activities
        WHERE user_id = NEW.user_id
          AND OLD.name = ANY(tags)
        ORDER BY id
        FOR NO KEY UPDATE;

        UPDATE activities
        SET tags = CASE
            WHEN NEW.name = ANY(tags) THEN array_remove(tags, OLD.name)
            ELSE array_replace(tags, OLD.name, NEW.name)
        END
        WHERE user_id = NEW.user_id
          AND OLD.name = ANY(tags);
    EXCEPTION WHEN OTHERS THEN
        PERFORM set_config('skadia.tag_rename_in_progress', v_prev_rename, true);
        RAISE;
    END;
    PERFORM set_config('skadia.tag_rename_in_progress', v_prev_rename, true);

    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trg_sync_system_tag_rename_into_activities_tags ON tags;
CREATE TRIGGER trg_sync_system_tag_rename_into_activities_tags
    AFTER UPDATE OF name ON tags
    FOR EACH ROW
    EXECUTE FUNCTION sync_system_tag_rename_into_activities_tags();

-- 5g. Set-based modifier resync using system_code, anti-hijacking seeding,
--     internal skip-gate save/restore, and global activities -> tags (sorted by id)
--     lock ordering.
CREATE OR REPLACE FUNCTION skadia_resync_system_modifier_tags(p_activity_ids UUID[])
RETURNS TABLE(junctions_inserted INT, junctions_deleted INT, tags_promoted INT, removals_dropped INT, system_tags_seeded INT)
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_prev_skip          TEXT := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), '');
    v_affected_tag_ids   UUID[];
    v_row_count          INT;
    v_junctions_inserted INT := 0;
    v_junctions_deleted  INT := 0;
    v_tags_promoted      INT := 0;
    v_removals_dropped   INT := 0;
    v_system_tags_seeded INT := 0;
    v_rec                RECORD;
BEGIN
    IF p_activity_ids IS NULL OR cardinality(p_activity_ids) = 0 THEN
        RETURN QUERY SELECT 0, 0, 0, 0, 0;
        RETURN;
    END IF;

    PERFORM set_config('skadia.skip_system_modifier_tag_sync', 'true', true);
    BEGIN
        -- 0. Enforce global lock order: lock target activities in deterministic
        --    PK order BEFORE touching or locking any tags rows.
        PERFORM 1
        FROM activities
        WHERE id = ANY(p_activity_ids)
        ORDER BY id
        FOR NO KEY UPDATE;

        -- 1. Ensure all 4 modifier system tags exist per affected user via
        --    system_code (never hijacking foreign custom tags).
        FOR v_rec IN
            SELECT DISTINCT a.user_id, m.system_code, m.default_name, m.color, m.text_color, m.description
            FROM activities a
            CROSS JOIN (VALUES
                ('is_indoor',   'Indoor',   '#3B82F6', '#FFFFFF', 'Automatisch bei Indoor-Aktivitäten'),
                ('is_commute',  'Pendeln',  '#6B7280', '#FFFFFF', 'Automatisch bei Pendel-Aktivitäten'),
                ('is_virtual',  'virtuell', '#8B5CF6', '#FFFFFF', 'Automatisch bei virtuellen Aktivitäten'),
                ('is_electric', 'E-Bike',   '#16A34A', '#FFFFFF', 'Automatisch bei elektrischen Radfahrten')
            ) AS m(system_code, default_name, color, text_color, description)
            WHERE a.id = ANY(p_activity_ids)
            ORDER BY a.user_id, m.system_code
        LOOP
            IF NOT EXISTS (
                SELECT 1 FROM tags
                WHERE user_id = v_rec.user_id AND system_code = v_rec.system_code
            ) THEN
                PERFORM skadia_ensure_system_tag(
                    v_rec.user_id,
                    v_rec.system_code,
                    v_rec.default_name,
                    v_rec.color,
                    v_rec.text_color,
                    'system',
                    v_rec.description
                );
                v_system_tags_seeded := v_system_tags_seeded + 1;
            END IF;
        END LOOP;

        -- Lock all affected modifier system tags in deterministic PK order AFTER activities.
        SELECT array_agg(DISTINCT t.id) INTO v_affected_tag_ids
        FROM activities a
        JOIN tags t ON t.user_id = a.user_id
                   AND t.is_system IS TRUE
                   AND t.system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
        WHERE a.id = ANY(p_activity_ids);

        IF v_affected_tag_ids IS NOT NULL AND cardinality(v_affected_tag_ids) > 0 THEN
            PERFORM 1 FROM tags WHERE id = ANY(v_affected_tag_ids) ORDER BY id FOR NO KEY UPDATE;
        END IF;

        -- 2a. Insert missing junctions FIRST (before any deletes).
        INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
        SELECT a.id, t.id, 'system'
        FROM activities a
        JOIN tags t ON t.user_id = a.user_id AND t.is_system IS TRUE
        WHERE a.id = ANY(p_activity_ids)
          AND (
              (t.system_code = 'is_indoor'   AND COALESCE(a.is_indoor, false))
              OR (t.system_code = 'is_commute'  AND COALESCE(a.is_commute, false))
              OR (t.system_code = 'is_virtual'  AND COALESCE(a.is_virtual, false))
              OR (t.system_code = 'is_electric' AND a.sport_type = 'cycling' AND COALESCE(a.is_electric, false))
          )
        ON CONFLICT (activity_id, tag_id) DO NOTHING;
        GET DIAGNOSTICS v_row_count = ROW_COUNT;
        v_junctions_inserted := v_row_count;

        -- 2b. Reconcile activities.tags TEXT[] using each user's live system tag names.
        UPDATE activities a
        SET tags = (
            SELECT COALESCE(array_agg(DISTINCT x ORDER BY x), ARRAY[]::text[])
            FROM (
                SELECT elem AS x
                FROM unnest(COALESCE(a.tags, ARRAY[]::text[])) AS elem
                WHERE NOT EXISTS (
                    SELECT 1
                    FROM tags t
                    WHERE t.user_id = a.user_id
                      AND t.is_system IS TRUE
                      AND t.system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
                      AND t.name = elem
                )
                UNION
                SELECT t.name AS x
                FROM tags t
                WHERE t.user_id = a.user_id
                  AND t.is_system IS TRUE
                  AND (
                      (t.system_code = 'is_indoor'   AND COALESCE(a.is_indoor, false))
                      OR (t.system_code = 'is_commute'  AND COALESCE(a.is_commute, false))
                      OR (t.system_code = 'is_virtual'  AND COALESCE(a.is_virtual, false))
                      OR (t.system_code = 'is_electric' AND a.sport_type = 'cycling' AND COALESCE(a.is_electric, false))
                  )
            ) AS merged
        )
        WHERE a.id = ANY(p_activity_ids);

        -- 2c. Delete junctions whose modifier flag now says the tag must NOT be attached.
        DELETE FROM activity_tags atg
        USING activities a, tags t
        WHERE atg.activity_id = a.id
          AND atg.tag_id = t.id
          AND a.id = ANY(p_activity_ids)
          AND t.is_system IS TRUE
          AND (
              (t.system_code = 'is_indoor'   AND NOT COALESCE(a.is_indoor, false))
              OR (t.system_code = 'is_commute'  AND NOT COALESCE(a.is_commute, false))
              OR (t.system_code = 'is_virtual'  AND NOT COALESCE(a.is_virtual, false))
              OR (t.system_code = 'is_electric' AND (a.sport_type <> 'cycling' OR NOT COALESCE(a.is_electric, false)))
          );
        GET DIAGNOSTICS v_row_count = ROW_COUNT;
        v_junctions_deleted := v_row_count;

        -- 3. Drop stale activity_tag_removals for modifier tags that should be present.
        DELETE FROM activity_tag_removals atr
        USING activities a, tags t
        WHERE atr.activity_id = a.id
          AND atr.tag_id = t.id
          AND a.id = ANY(p_activity_ids)
          AND t.is_system IS TRUE
          AND (
              (t.system_code = 'is_indoor'   AND COALESCE(a.is_indoor, false))
              OR (t.system_code = 'is_commute'  AND COALESCE(a.is_commute, false))
              OR (t.system_code = 'is_virtual'  AND COALESCE(a.is_virtual, false))
              OR (t.system_code = 'is_electric' AND a.sport_type = 'cycling' AND COALESCE(a.is_electric, false))
          );
        GET DIAGNOSTICS v_row_count = ROW_COUNT;
        v_removals_dropped := v_row_count;

        -- 4. Recompute activity_count for affected modifier tags (locked FOR UPDATE above;
        --    fresh statement snapshot sees all committed and in-tx junction changes).
        IF v_affected_tag_ids IS NOT NULL AND cardinality(v_affected_tag_ids) > 0 THEN
            UPDATE tags
            SET activity_count = (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = tags.id)
            WHERE id = ANY(v_affected_tag_ids);
        END IF;
    EXCEPTION WHEN OTHERS THEN
        PERFORM set_config('skadia.skip_system_modifier_tag_sync', v_prev_skip, true);
        RAISE;
    END;

    PERFORM set_config('skadia.skip_system_modifier_tag_sync', v_prev_skip, true);
    RETURN QUERY SELECT v_junctions_inserted, v_junctions_deleted, v_tags_promoted, v_removals_dropped, v_system_tags_seeded;
END;
$$;

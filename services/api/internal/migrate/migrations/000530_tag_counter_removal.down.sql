COMMENT ON COLUMN public.tags.activity_count IS NULL;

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

CREATE TRIGGER trg_activity_tags_after_delete
    AFTER DELETE ON activity_tags
    FOR EACH ROW
    EXECUTE FUNCTION trg_update_tag_activity_count();

CREATE TRIGGER trg_activity_tags_after_insert
    AFTER INSERT ON activity_tags
    FOR EACH ROW
    EXECUTE FUNCTION trg_update_tag_activity_count();

CREATE TRIGGER trg_activity_tags_after_update_tag_id
    AFTER UPDATE OF tag_id ON activity_tags
    FOR EACH ROW
    EXECUTE FUNCTION trg_update_tag_activity_count();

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

-- The triggers block writes to activity_tags until the end of the transaction,
-- so the counters stay right from here on. One account at a time, for a role
-- that is subject to the row policies.
DO $$
DECLARE
    v_prev_uid TEXT := COALESCE(current_setting('app.current_user_id', true), '');
    v_uid UUID;
BEGIN
    FOR v_uid IN SELECT id FROM users ORDER BY id LOOP
        PERFORM set_config('app.current_user_id', v_uid::text, true);
        PERFORM 1 FROM tags WHERE user_id = v_uid ORDER BY id FOR NO KEY UPDATE;
        UPDATE tags t
        SET activity_count = (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = t.id)
        WHERE t.user_id = v_uid;
    END LOOP;
    PERFORM set_config('app.current_user_id', v_prev_uid, true);
END
$$;

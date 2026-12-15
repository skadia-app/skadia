-- 000441_tag_system_codes_and_modifier_sync.down.sql
--
-- Reverses 000441_tag_system_codes_and_modifier_sync.up.sql:
--   1. Restores pre-000441 triggers and function bodies (000353 / 000221 / 000162).
--   2. Resets users.system_artifacts_version so the startup sweep re-runs after
--      rollback or re-upgrade instead of suppressing repair.
--   3. Drops skadia_ensure_system_tag, idx_tags_user_system_code,
--      chk_tags_system_code_requires_system, and tags.system_code.
--
-- Documented one-way non-destructive data normalizations (intentionally not
-- undone on down migration):
--   - Promotion of existing 'Wettkampf' rows to is_system=true/category='system'
--     and consolidation of multi-case duplicate race variants
--   - Intervalltraining is_auto=false and assigned_by='rule'
--   - Materialization of AMRAP/EMOM tags and junctions
--   - is_virtual => exclude_from_heatmap backfill and stale heatmap cache purge

SELECT pg_advisory_xact_lock(hashtext('skadia_tag_system_codes_and_modifier_sync'), 1);

-- 1. Restore pre-000441 triggers and function bodies.
DROP TRIGGER IF EXISTS trg_lock_activities_before_tag_rename ON tags;
DROP FUNCTION IF EXISTS lock_activities_before_tag_rename();

DROP TRIGGER IF EXISTS trg_sync_system_modifier_junctions ON activities;
DROP FUNCTION IF EXISTS sync_system_modifier_junctions();

DROP TRIGGER IF EXISTS trg_activity_tags_after_insert ON activity_tags;
DROP TRIGGER IF EXISTS trg_activity_tags_after_update_tag_id ON activity_tags;

CREATE OR REPLACE FUNCTION trg_update_tag_activity_count()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    UPDATE tags
    SET activity_count = (
        SELECT COUNT(DISTINCT activity_id)
        FROM activity_tags
        WHERE tag_id = OLD.tag_id
    )
    WHERE id = OLD.tag_id;
    RETURN NULL;
END;
$$;

CREATE OR REPLACE FUNCTION sync_system_flags_and_tags() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_tag_id UUID;
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_rename_in_progress BOOLEAN := COALESCE(current_setting('skadia.tag_rename_in_progress', true), 'false') = 'true';
    v_indoor_was   BOOLEAN;
    v_indoor_now   BOOLEAN;
    v_commute_was  BOOLEAN;
    v_commute_now  BOOLEAN;
    v_electric_was BOOLEAN;
    v_electric_now BOOLEAN;
    v_reserved_tag_ids UUID[];
BEGIN
    IF v_rename_in_progress THEN
        RETURN NEW;
    END IF;

    IF TG_OP = 'INSERT' THEN
        IF NEW.tags IS NOT NULL THEN
            NEW.is_indoor := COALESCE(NEW.is_indoor, false) OR 'Indoor' = ANY(COALESCE(NEW.tags, '{}'));
            NEW.is_commute := COALESCE(NEW.is_commute, false) OR 'Pendeln' = ANY(COALESCE(NEW.tags, '{}'));
            IF NEW.sport_type = 'cycling' THEN
                NEW.is_electric := COALESCE(NEW.is_electric, false) OR 'E-Bike' = ANY(COALESCE(NEW.tags, '{}'));
            ELSIF 'E-Bike' = ANY(COALESCE(NEW.tags, '{}')) THEN
                NEW.tags := array_remove(NEW.tags, 'E-Bike');
            END IF;
        END IF;

        IF NOT v_skip_outbound THEN
            IF COALESCE(NEW.is_indoor, false) AND NOT ('Indoor' = ANY(COALESCE(NEW.tags, '{}'))) THEN
                NEW.tags := array_append(COALESCE(NEW.tags, '{}'), 'Indoor');
            END IF;
            IF COALESCE(NEW.is_commute, false) AND NOT ('Pendeln' = ANY(COALESCE(NEW.tags, '{}'))) THEN
                NEW.tags := array_append(COALESCE(NEW.tags, '{}'), 'Pendeln');
            END IF;
            IF NEW.sport_type = 'cycling' AND COALESCE(NEW.is_electric, false) AND NOT ('E-Bike' = ANY(COALESCE(NEW.tags, '{}'))) THEN
                NEW.tags := array_append(COALESCE(NEW.tags, '{}'), 'E-Bike');
            ELSIF NEW.sport_type <> 'cycling' AND 'E-Bike' = ANY(COALESCE(NEW.tags, '{}')) THEN
                NEW.tags := array_remove(NEW.tags, 'E-Bike');
            END IF;
        END IF;

        RETURN NEW;
    END IF;

    IF NEW.tags IS DISTINCT FROM OLD.tags THEN
        v_indoor_was   := 'Indoor'  = ANY(COALESCE(OLD.tags, '{}'));
        v_indoor_now   := 'Indoor'  = ANY(COALESCE(NEW.tags, '{}'));
        v_commute_was  := 'Pendeln' = ANY(COALESCE(OLD.tags, '{}'));
        v_commute_now  := 'Pendeln' = ANY(COALESCE(NEW.tags, '{}'));
        v_electric_was := 'E-Bike'  = ANY(COALESCE(OLD.tags, '{}'));
        v_electric_now := 'E-Bike'  = ANY(COALESCE(NEW.tags, '{}'));

        IF v_indoor_was IS DISTINCT FROM v_indoor_now THEN
            NEW.is_indoor := v_indoor_now;
        END IF;
        IF v_commute_was IS DISTINCT FROM v_commute_now THEN
            NEW.is_commute := v_commute_now;
        END IF;

        IF NEW.sport_type = 'cycling' AND v_electric_was IS DISTINCT FROM v_electric_now THEN
            NEW.is_electric := v_electric_now;
        END IF;
    END IF;

    IF v_skip_outbound THEN
        RETURN NEW;
    END IF;

    SELECT array_agg(id ORDER BY id) INTO v_reserved_tag_ids
    FROM tags
    WHERE user_id = NEW.user_id
      AND name IN ('Indoor', 'Pendeln', 'virtuell', 'E-Bike')
      AND is_system = true;

    IF v_reserved_tag_ids IS NOT NULL AND cardinality(v_reserved_tag_ids) > 0 THEN
        PERFORM 1 FROM tags WHERE id = ANY(v_reserved_tag_ids) ORDER BY id FOR UPDATE;
    END IF;

    IF NEW.tags IS DISTINCT FROM OLD.tags
       AND NEW.sport_type <> 'cycling'
       AND 'E-Bike' = ANY(COALESCE(NEW.tags, '{}'))
    THEN
        NEW.tags := array_remove(NEW.tags, 'E-Bike');
        SELECT id INTO v_tag_id FROM tags WHERE id = ANY(v_reserved_tag_ids) AND name = 'E-Bike';
        IF v_tag_id IS NOT NULL THEN
            DELETE FROM activity_tags WHERE activity_id = NEW.id AND tag_id = v_tag_id;
            UPDATE tags SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = v_tag_id) WHERE id = v_tag_id;
        END IF;
    END IF;

    IF NEW.is_indoor IS DISTINCT FROM OLD.is_indoor THEN
        SELECT id INTO v_tag_id FROM tags WHERE id = ANY(v_reserved_tag_ids) AND name = 'Indoor';
        IF NEW.is_indoor AND NOT ('Indoor' = ANY(COALESCE(NEW.tags, '{}'))) THEN
            NEW.tags := array_append(COALESCE(NEW.tags, '{}'), 'Indoor');
            IF v_tag_id IS NOT NULL THEN
                INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES (NEW.id, v_tag_id, 'trigger') ON CONFLICT (activity_id, tag_id) DO NOTHING;
                UPDATE tags SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = v_tag_id) WHERE id = v_tag_id;
            END IF;
        ELSIF NOT NEW.is_indoor AND 'Indoor' = ANY(COALESCE(NEW.tags, '{}')) THEN
            NEW.tags := array_remove(NEW.tags, 'Indoor');
            IF v_tag_id IS NOT NULL THEN
                DELETE FROM activity_tags WHERE activity_id = NEW.id AND tag_id = v_tag_id;
                UPDATE tags SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = v_tag_id) WHERE id = v_tag_id;
            END IF;
        END IF;
    END IF;

    IF NEW.is_electric IS DISTINCT FROM OLD.is_electric OR NEW.sport_type IS DISTINCT FROM OLD.sport_type THEN
        SELECT id INTO v_tag_id FROM tags WHERE id = ANY(v_reserved_tag_ids) AND name = 'E-Bike';

        IF v_tag_id IS NOT NULL AND NEW.sport_type = 'cycling' AND NEW.is_electric AND NOT ('E-Bike' = ANY(COALESCE(NEW.tags, '{}'))) THEN
            NEW.tags := array_append(COALESCE(NEW.tags, '{}'), 'E-Bike');
            INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES (NEW.id, v_tag_id, 'trigger') ON CONFLICT (activity_id, tag_id) DO NOTHING;
            UPDATE tags SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = v_tag_id) WHERE id = v_tag_id;
        ELSIF (NEW.sport_type <> 'cycling' OR NOT NEW.is_electric) AND 'E-Bike' = ANY(COALESCE(NEW.tags, '{}')) THEN
            NEW.tags := array_remove(NEW.tags, 'E-Bike');
            IF v_tag_id IS NOT NULL THEN
                DELETE FROM activity_tags WHERE activity_id = NEW.id AND tag_id = v_tag_id;
                UPDATE tags SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = v_tag_id) WHERE id = v_tag_id;
            END IF;
        ELSIF v_tag_id IS NOT NULL AND NEW.sport_type <> 'cycling' AND OLD.sport_type = 'cycling' THEN
            DELETE FROM activity_tags WHERE activity_id = NEW.id AND tag_id = v_tag_id;
            UPDATE tags SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = v_tag_id) WHERE id = v_tag_id;
        END IF;
    END IF;

    IF NEW.is_commute IS DISTINCT FROM OLD.is_commute THEN
        SELECT id INTO v_tag_id FROM tags WHERE id = ANY(v_reserved_tag_ids) AND name = 'Pendeln';
        IF NEW.is_commute AND NOT ('Pendeln' = ANY(COALESCE(NEW.tags, '{}'))) THEN
            NEW.tags := array_append(COALESCE(NEW.tags, '{}'), 'Pendeln');
            IF v_tag_id IS NOT NULL THEN
                INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES (NEW.id, v_tag_id, 'trigger') ON CONFLICT (activity_id, tag_id) DO NOTHING;
                UPDATE tags SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = v_tag_id) WHERE id = v_tag_id;
            END IF;
        ELSIF NOT NEW.is_commute AND 'Pendeln' = ANY(COALESCE(NEW.tags, '{}')) THEN
            NEW.tags := array_remove(NEW.tags, 'Pendeln');
            IF v_tag_id IS NOT NULL THEN
                DELETE FROM activity_tags WHERE activity_id = NEW.id AND tag_id = v_tag_id;
                UPDATE tags SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = v_tag_id) WHERE id = v_tag_id;
            END IF;
        END IF;
    END IF;

    RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION sync_system_flags_and_tags_insert_junction() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_tag_id UUID;
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_reserved_tag_ids UUID[];
BEGIN
    IF v_skip_outbound THEN
        RETURN NULL;
    END IF;

    SELECT array_agg(id ORDER BY id) INTO v_reserved_tag_ids
    FROM tags
    WHERE user_id = NEW.user_id
      AND name IN ('Indoor', 'Pendeln', 'virtuell', 'E-Bike')
      AND is_system = true;

    IF v_reserved_tag_ids IS NOT NULL AND cardinality(v_reserved_tag_ids) > 0 THEN
        PERFORM 1 FROM tags WHERE id = ANY(v_reserved_tag_ids) ORDER BY id FOR UPDATE;
    END IF;

    IF COALESCE(NEW.is_indoor, false) THEN
        SELECT id INTO v_tag_id FROM tags WHERE id = ANY(v_reserved_tag_ids) AND name = 'Indoor';
        IF v_tag_id IS NOT NULL THEN
            INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES (NEW.id, v_tag_id, 'trigger') ON CONFLICT (activity_id, tag_id) DO NOTHING;
            UPDATE tags SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = v_tag_id) WHERE id = v_tag_id;
        END IF;
    END IF;

    IF NEW.sport_type = 'cycling' AND COALESCE(NEW.is_electric, false) THEN
        SELECT id INTO v_tag_id FROM tags WHERE id = ANY(v_reserved_tag_ids) AND name = 'E-Bike';
        IF v_tag_id IS NOT NULL THEN
            INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES (NEW.id, v_tag_id, 'trigger') ON CONFLICT (activity_id, tag_id) DO NOTHING;
            UPDATE tags SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = v_tag_id) WHERE id = v_tag_id;
        END IF;
    END IF;

    IF COALESCE(NEW.is_commute, false) THEN
        SELECT id INTO v_tag_id FROM tags WHERE id = ANY(v_reserved_tag_ids) AND name = 'Pendeln';
        IF v_tag_id IS NOT NULL THEN
            INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES (NEW.id, v_tag_id, 'trigger') ON CONFLICT (activity_id, tag_id) DO NOTHING;
            UPDATE tags SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = v_tag_id) WHERE id = v_tag_id;
        END IF;
    END IF;

    RETURN NULL;
END;
$$;

CREATE OR REPLACE FUNCTION sync_virtual_tag() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_tag_id UUID;
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_rename_in_progress BOOLEAN := COALESCE(current_setting('skadia.tag_rename_in_progress', true), 'false') = 'true';
BEGIN
    IF v_rename_in_progress THEN
        RETURN NEW;
    END IF;

    IF NEW.is_virtual IS DISTINCT FROM OLD.is_virtual THEN
        IF NEW.is_virtual THEN
            IF NOT v_skip_outbound THEN
                IF NOT ('virtuell' = ANY(COALESCE(NEW.tags, '{}'))) THEN
                    NEW.tags := array_append(COALESCE(NEW.tags, '{}'), 'virtuell');
                END IF;
                SELECT id INTO v_tag_id FROM tags WHERE user_id = NEW.user_id AND name = 'virtuell';
                IF v_tag_id IS NOT NULL THEN
                    INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
                    VALUES (NEW.id, v_tag_id, 'system')
                    ON CONFLICT (activity_id, tag_id) DO NOTHING;
                END IF;
            END IF;
        ELSE
            IF NOT v_skip_outbound THEN
                NEW.tags := array_remove(NEW.tags, 'virtuell');
                SELECT id INTO v_tag_id FROM tags WHERE user_id = NEW.user_id AND name = 'virtuell';
                IF v_tag_id IS NOT NULL THEN
                    DELETE FROM activity_tags WHERE activity_id = NEW.id AND tag_id = v_tag_id;
                END IF;
            END IF;
        END IF;
    END IF;
    RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION sync_virtual_tag_insert() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
BEGIN
    IF NEW.is_virtual AND NOT v_skip_outbound THEN
        IF NOT ('virtuell' = ANY(COALESCE(NEW.tags, '{}'))) THEN
            NEW.tags := array_append(COALESCE(NEW.tags, '{}'), 'virtuell');
        END IF;
    END IF;
    RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION sync_virtual_tag_insert_junction() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_tag_id UUID;
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
BEGIN
    IF v_skip_outbound THEN
        RETURN NULL;
    END IF;
    IF NEW.is_virtual THEN
        SELECT id INTO v_tag_id FROM tags WHERE user_id = NEW.user_id AND name = 'virtuell';
        IF v_tag_id IS NOT NULL THEN
            INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
            VALUES (NEW.id, v_tag_id, 'system')
            ON CONFLICT (activity_id, tag_id) DO NOTHING;
        END IF;
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trg_sync_system_flags_and_tags ON activities;
CREATE TRIGGER trg_sync_system_flags_and_tags
    BEFORE INSERT OR UPDATE OF tags, sport_type, is_indoor, is_electric, is_commute ON activities
    FOR EACH ROW
    EXECUTE FUNCTION sync_system_flags_and_tags();

CREATE TRIGGER trg_sync_system_flags_and_tags_insert_junction
    AFTER INSERT ON activities
    FOR EACH ROW
    EXECUTE FUNCTION sync_system_flags_and_tags_insert_junction();

CREATE TRIGGER trg_sync_virtual_tag
    BEFORE UPDATE OF is_virtual ON activities
    FOR EACH ROW
    EXECUTE FUNCTION sync_virtual_tag();

CREATE TRIGGER trg_sync_virtual_tag_insert
    BEFORE INSERT ON activities
    FOR EACH ROW
    EXECUTE FUNCTION sync_virtual_tag_insert();

CREATE TRIGGER trg_sync_virtual_tag_insert_junction
    AFTER INSERT ON activities
    FOR EACH ROW
    EXECUTE FUNCTION sync_virtual_tag_insert_junction();

CREATE OR REPLACE FUNCTION prevent_virtual_tag_removal() RETURNS TRIGGER AS $$
DECLARE
    v_tag_name TEXT;
    v_is_virtual BOOLEAN;
BEGIN
    SELECT name INTO v_tag_name FROM tags WHERE id = OLD.tag_id;
    IF v_tag_name = 'virtuell' THEN
        SELECT is_virtual INTO v_is_virtual FROM activities WHERE id = OLD.activity_id;
        IF v_is_virtual THEN
            RAISE EXCEPTION 'Tag "virtuell" kann nicht von virtuellen Aktivitäten entfernt werden';
        END IF;
    END IF;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION sync_system_modifier_tags_on_junction_delete() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
    v_tag_name TEXT;
    v_is_system BOOLEAN;
    v_user_id UUID;
BEGIN
    IF v_skip_outbound THEN
        RETURN NULL;
    END IF;

    IF pg_trigger_depth() > 1 THEN
        RETURN NULL;
    END IF;

    SELECT t.name, t.is_system, t.user_id
      INTO v_tag_name, v_is_system, v_user_id
      FROM tags t WHERE t.id = OLD.tag_id;

    IF v_tag_name IS NULL OR NOT COALESCE(v_is_system, false) THEN
        RETURN NULL;
    END IF;

    IF v_tag_name = 'Indoor' THEN
        UPDATE activities
        SET is_indoor = false,
            tags = array_remove(COALESCE(tags, ARRAY[]::text[]), 'Indoor')
        WHERE id = OLD.activity_id
          AND user_id = v_user_id;
    ELSIF v_tag_name = 'Pendeln' THEN
        UPDATE activities
        SET is_commute = false,
            tags = array_remove(COALESCE(tags, ARRAY[]::text[]), 'Pendeln')
        WHERE id = OLD.activity_id
          AND user_id = v_user_id;
    ELSIF v_tag_name = 'virtuell' THEN
        UPDATE activities
        SET is_virtual = false,
            tags = array_remove(COALESCE(tags, ARRAY[]::text[]), 'virtuell')
        WHERE id = OLD.activity_id
          AND user_id = v_user_id;
    ELSIF v_tag_name = 'E-Bike' THEN
        UPDATE activities
        SET is_electric = CASE WHEN sport_type = 'cycling' THEN false ELSE is_electric END,
            tags = array_remove(COALESCE(tags, ARRAY[]::text[]), 'E-Bike')
        WHERE id = OLD.activity_id
          AND user_id = v_user_id;
    ELSE
        RETURN NULL;
    END IF;

    RETURN NULL;
END;
$$;

CREATE OR REPLACE FUNCTION sync_system_tag_rename_into_activities_tags() RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_skip_outbound BOOLEAN := COALESCE(current_setting('skadia.skip_system_modifier_tag_sync', true), 'false') = 'true';
BEGIN
    IF v_skip_outbound THEN
        RETURN NULL;
    END IF;

    IF NOT (COALESCE(OLD.is_system, false) OR COALESCE(NEW.is_system, false)) THEN
        RETURN NULL;
    END IF;

    IF OLD.name IS NOT DISTINCT FROM NEW.name THEN
        RETURN NULL;
    END IF;

    PERFORM set_config('skadia.tag_rename_in_progress', 'true', true);
    UPDATE activities
    SET tags = array_replace(tags, OLD.name, NEW.name)
    WHERE user_id = NEW.user_id
      AND OLD.name = ANY(tags);
    PERFORM set_config('skadia.tag_rename_in_progress', 'false', true);

    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trg_sync_system_tag_rename_into_activities_tags ON tags;
CREATE TRIGGER trg_sync_system_tag_rename_into_activities_tags
    AFTER UPDATE OF name ON tags
    FOR EACH ROW
    EXECUTE FUNCTION sync_system_tag_rename_into_activities_tags();

CREATE OR REPLACE FUNCTION skadia_resync_system_modifier_tags(p_activity_ids UUID[])
RETURNS TABLE(junctions_inserted INT, junctions_deleted INT, tags_promoted INT, removals_dropped INT, system_tags_seeded INT)
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    v_affected_tag_ids UUID[];
    v_row_count        INT;
    v_junctions_inserted  INT := 0;
    v_junctions_deleted   INT := 0;
    v_tags_promoted       INT := 0;
    v_removals_dropped    INT := 0;
    v_system_tags_seeded  INT := 0;
BEGIN
    IF p_activity_ids IS NULL OR cardinality(p_activity_ids) = 0 THEN
        RETURN QUERY SELECT 0, 0, 0, 0, 0;
        RETURN;
    END IF;

    UPDATE tags t
    SET is_system = true,
        category = 'system',
        is_auto = false
    FROM activities a
    WHERE a.id = ANY(p_activity_ids)
      AND t.user_id = a.user_id
      AND t.name IN ('Indoor', 'Pendeln', 'virtuell', 'E-Bike')
      AND t.is_system = false;
    GET DIAGNOSTICS v_row_count = ROW_COUNT;
    v_tags_promoted := v_row_count;

    INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto, description)
    SELECT DISTINCT a.user_id, n.name, n.color, n.text_color, 'system', true, false, n.description
    FROM activities a
    CROSS JOIN (VALUES
        ('Indoor',   '#3B82F6', '#FFFFFF', 'Automatisch bei Indoor-Aktivitäten'),
        ('Pendeln',  '#6B7280', '#FFFFFF', 'Automatisch bei Pendel-Aktivitäten'),
        ('virtuell', '#8B5CF6', '#FFFFFF', 'Automatisch bei virtuellen Aktivitäten'),
        ('E-Bike',   '#16A34A', '#FFFFFF', 'Automatisch bei elektrischen Radfahrten')
    ) AS n(name, color, text_color, description)
    WHERE a.id = ANY(p_activity_ids)
    ON CONFLICT (user_id, name) DO NOTHING;
    GET DIAGNOSTICS v_row_count = ROW_COUNT;
    v_system_tags_seeded := v_row_count;

    INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
    SELECT a.id, t.id, 'system'
    FROM activities a
    JOIN tags t ON t.user_id = a.user_id AND t.is_system = true
    WHERE a.id = ANY(p_activity_ids)
      AND (
          (t.name = 'Indoor'   AND COALESCE(a.is_indoor,   false))
          OR (t.name = 'Pendeln'  AND COALESCE(a.is_commute,  false))
          OR (t.name = 'virtuell' AND COALESCE(a.is_virtual,  false))
          OR (t.name = 'E-Bike'   AND a.sport_type = 'cycling' AND COALESCE(a.is_electric, false))
      )
    ON CONFLICT (activity_id, tag_id) DO NOTHING;
    GET DIAGNOSTICS v_row_count = ROW_COUNT;
    v_junctions_inserted := v_row_count;

    UPDATE activities a
    SET tags = (
        SELECT COALESCE(array_agg(DISTINCT x ORDER BY x), ARRAY[]::text[])
        FROM unnest(
            COALESCE(
                array_remove(
                    array_remove(
                        array_remove(
                            array_remove(COALESCE(a.tags, ARRAY[]::text[]), 'Indoor'),
                            'Pendeln'
                        ),
                        'virtuell'
                    ),
                    'E-Bike'
                ),
                ARRAY[]::text[]
            )
            ||
            CASE WHEN COALESCE(a.is_indoor,  false) THEN ARRAY['Indoor']::text[]   ELSE ARRAY[]::text[] END
            ||
            CASE WHEN COALESCE(a.is_commute, false) THEN ARRAY['Pendeln']::text[]  ELSE ARRAY[]::text[] END
            ||
            CASE WHEN COALESCE(a.is_virtual, false) THEN ARRAY['virtuell']::text[] ELSE ARRAY[]::text[] END
            ||
            CASE WHEN a.sport_type = 'cycling' AND COALESCE(a.is_electric, false)
                 THEN ARRAY['E-Bike']::text[] ELSE ARRAY[]::text[] END
        ) AS x
    )
    WHERE a.id = ANY(p_activity_ids);

    DELETE FROM activity_tags at
    USING activities a, tags t
    WHERE at.activity_id = a.id
      AND at.tag_id = t.id
      AND a.id = ANY(p_activity_ids)
      AND t.is_system = true
      AND (
          (t.name = 'Indoor'   AND NOT COALESCE(a.is_indoor,   false))
          OR (t.name = 'Pendeln'  AND NOT COALESCE(a.is_commute,  false))
          OR (t.name = 'virtuell' AND NOT COALESCE(a.is_virtual,  false))
          OR (t.name = 'E-Bike'   AND (a.sport_type <> 'cycling' OR NOT COALESCE(a.is_electric, false)))
      );
    GET DIAGNOSTICS v_row_count = ROW_COUNT;
    v_junctions_deleted := v_row_count;

    DELETE FROM activity_tag_removals atr
    USING activities a, tags t
    WHERE atr.activity_id = a.id
      AND atr.tag_id = t.id
      AND a.id = ANY(p_activity_ids)
      AND t.is_system = true
      AND (
          (t.name = 'Indoor'   AND COALESCE(a.is_indoor,   false))
          OR (t.name = 'Pendeln'  AND COALESCE(a.is_commute,  false))
          OR (t.name = 'virtuell' AND COALESCE(a.is_virtual,  false))
          OR (t.name = 'E-Bike'   AND a.sport_type = 'cycling' AND COALESCE(a.is_electric, false))
      );
    GET DIAGNOSTICS v_row_count = ROW_COUNT;
    v_removals_dropped := v_row_count;

    SELECT array_agg(DISTINCT t.id) INTO v_affected_tag_ids
    FROM activities a
    JOIN tags t ON t.user_id = a.user_id
                 AND t.is_system = true
                 AND t.name IN ('Indoor', 'Pendeln', 'virtuell', 'E-Bike')
    WHERE a.id = ANY(p_activity_ids);

    IF v_affected_tag_ids IS NOT NULL AND cardinality(v_affected_tag_ids) > 0 THEN
        PERFORM 1 FROM tags WHERE id = ANY(v_affected_tag_ids) ORDER BY id FOR UPDATE;

        UPDATE tags
        SET activity_count = (SELECT COUNT(*) FROM activity_tags WHERE tag_id = tags.id)
        WHERE id = ANY(v_affected_tag_ids);
    END IF;

    RETURN QUERY SELECT v_junctions_inserted, v_junctions_deleted, v_tags_promoted, v_removals_dropped, v_system_tags_seeded;
END;
$$;

-- 2. Reset system_artifacts_version so the startup sweep re-runs after rollback
--    or re-upgrade instead of suppressing repair.
UPDATE users
SET system_artifacts_version = 0
WHERE system_artifacts_version > 0;

-- 3. Drop helper function, index, constraint, and column.
DROP FUNCTION IF EXISTS skadia_ensure_system_tag(UUID, TEXT, TEXT, TEXT, TEXT, TEXT, TEXT);
DROP INDEX IF EXISTS public.idx_tags_user_system_code;
ALTER TABLE public.tags DROP CONSTRAINT IF EXISTS chk_tags_system_code_requires_system;
ALTER TABLE public.tags DROP COLUMN IF EXISTS system_code;

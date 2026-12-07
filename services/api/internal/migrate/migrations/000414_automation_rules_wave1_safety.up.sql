-- 1. Remove historical cross-user junction rows (activity owner != tag owner)
--    and recompute activity_count for every affected tag. The virtual-tag
--    removal guard is disabled only for this cleanup, inside the migration
--    transaction, so a corrupt row pointing at a foreign 'virtuell' tag of a
--    virtual activity can be removed. The junction-delete sync trigger scopes
--    its activities UPDATE to the tag owner, so it never touches the foreign
--    activity row.
--
--    The foreign tag's name is also removed from the activity's tags[] cache,
--    so it no longer exposes another user's tag name. It is kept when the
--    activity owner has an own same-named tag on that activity, and for
--    system tags and reserved modifier names, which drive the activity's
--    modifier flags and are not user-specific. The tags[] rewrite runs under
--    skadia.tag_rename_in_progress (as the tag-rename propagation does), so
--    sync_system_flags_and_tags treats it as a label-only change and leaves
--    flags, junctions and counts untouched. It runs before the junction
--    delete so the foreign junctions still identify the names to remove.
DO $$
DECLARE
    v_affected_tags UUID[];
BEGIN
    SELECT array_agg(DISTINCT at.tag_id) INTO v_affected_tags
    FROM activity_tags at
    JOIN activities a ON a.id = at.activity_id
    JOIN tags t ON t.id = at.tag_id
    WHERE a.user_id <> t.user_id;

    IF v_affected_tags IS NOT NULL THEN
        PERFORM set_config('skadia.tag_rename_in_progress', 'true', true);
        UPDATE activities a
        SET tags = (
            SELECT COALESCE(array_agg(u.elem ORDER BY u.ord), '{}')
            FROM unnest(a.tags) WITH ORDINALITY AS u(elem, ord)
            WHERE u.elem IS NULL OR NOT (u.elem = ANY(f.names))
        )
        FROM (
            SELECT at.activity_id, array_agg(DISTINCT t.name) AS names
            FROM activity_tags at
            JOIN activities fa ON fa.id = at.activity_id
            JOIN tags t ON t.id = at.tag_id
            WHERE fa.user_id <> t.user_id
              AND NOT COALESCE(t.is_system, false)
              AND t.name NOT IN ('Indoor', 'Pendeln', 'virtuell', 'E-Bike')
              AND NOT EXISTS (
                  SELECT 1
                  FROM activity_tags own
                  JOIN tags ot ON ot.id = own.tag_id
                  WHERE own.activity_id = at.activity_id
                    AND ot.user_id = fa.user_id
                    AND ot.name = t.name
              )
            GROUP BY at.activity_id
        ) f
        WHERE a.id = f.activity_id
          AND a.tags && f.names;
        PERFORM set_config('skadia.tag_rename_in_progress', 'false', true);

        ALTER TABLE activity_tags DISABLE TRIGGER trg_prevent_virtual_tag_removal;
        DELETE FROM activity_tags at
        USING activities a, tags t
        WHERE at.activity_id = a.id
          AND at.tag_id = t.id
          AND a.user_id <> t.user_id;
        ALTER TABLE activity_tags ENABLE TRIGGER trg_prevent_virtual_tag_removal;

        UPDATE tags t
        SET activity_count = (SELECT COUNT(*) FROM activity_tags at WHERE at.tag_id = t.id)
        WHERE t.id = ANY(v_affected_tags);
    END IF;
END;
$$;

-- 2. Reject any future junction row whose activity and tag belong to
--    different users.
CREATE OR REPLACE FUNCTION activity_tags_user_match()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    activity_owner_id UUID;
    tag_owner_id UUID;
BEGIN
    SELECT user_id INTO activity_owner_id FROM activities WHERE id = NEW.activity_id;
    SELECT user_id INTO tag_owner_id      FROM tags       WHERE id = NEW.tag_id;
    IF activity_owner_id IS NULL OR tag_owner_id IS NULL THEN
        RAISE EXCEPTION 'activity_tags_user_match missing referenced row';
    END IF;
    IF activity_owner_id <> tag_owner_id THEN
        RAISE EXCEPTION 'activity_tags_user_match user_id mismatch';
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS trg_activity_tags_user_match ON activity_tags;
CREATE TRIGGER trg_activity_tags_user_match
BEFORE INSERT OR UPDATE OF activity_id, tag_id
ON activity_tags
FOR EACH ROW
EXECUTE FUNCTION activity_tags_user_match();

-- 3. Backfill NULL booleans before adding NOT NULL constraints.
--    Derive is_indoor from tags[] if NULL so trg_sync_system_flags_and_tags
--    does not strip an existing 'Indoor' tag when normalizing NULL -> false.
UPDATE activities
SET is_indoor = ('Indoor' = ANY(COALESCE(tags, '{}')))
WHERE is_indoor IS NULL;

UPDATE activities
SET hide_map = false
WHERE hide_map IS NULL;

UPDATE activities
SET is_round_trip = false
WHERE is_round_trip IS NULL;

ALTER TABLE activities
    ALTER COLUMN is_indoor SET DEFAULT false,
    ALTER COLUMN is_indoor SET NOT NULL,
    ALTER COLUMN hide_map SET DEFAULT false,
    ALTER COLUMN hide_map SET NOT NULL,
    ALTER COLUMN is_round_trip SET DEFAULT false,
    ALTER COLUMN is_round_trip SET NOT NULL;

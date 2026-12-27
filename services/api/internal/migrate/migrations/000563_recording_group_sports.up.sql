SET LOCAL lock_timeout = '500ms';

ALTER TABLE public.recording_groups
    ADD COLUMN sport_choice text NOT NULL DEFAULT 'auto'
        CHECK (sport_choice IN ('auto', 'chosen', 'keep')),
    ADD COLUMN sport_retry_at timestamptz,
    ADD COLUMN sport_attempts integer NOT NULL DEFAULT 0 CHECK (sport_attempts >= 0);

ALTER TABLE public.recording_group_members
    ADD COLUMN sport_sync text NOT NULL DEFAULT 'new'
        CHECK (sport_sync IN ('new', 'open', 'matched')),
    ADD COLUMN sport_from_rule boolean NOT NULL DEFAULT false,
    ADD COLUMN sport_baseline jsonb;

-- A missing comparison is distinct from a comparison with an unknown sport.
-- Virtual status belongs to the individual track and never enters the tuple.
CREATE FUNCTION public.recording_sport_snapshot(text, text, boolean, boolean)
RETURNS jsonb LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT pg_catalog.jsonb_build_array($1, NULLIF($2, ''), $3, $4)
$$;
REVOKE ALL ON FUNCTION public.recording_sport_snapshot(text, text, boolean, boolean) FROM PUBLIC;

CREATE INDEX recording_group_sports_due ON public.recording_group_members (group_id)
    WHERE sport_sync = 'new';

-- The account reader needs the membership, not the history of sport choices.
DO $$
DECLARE
    reader name := public.skadia_db_role('skadia_readonly');
BEGIN
    EXECUTE format('REVOKE SELECT ON public.recording_group_members FROM %I', reader);
    EXECUTE format('GRANT SELECT (group_id, activity_id, is_fused) ON public.recording_group_members TO %I', reader);
END $$;

-- Early writers copied a sport when creating a group. Only the matching
-- manual choices of all comparable recordings establish a deliberate choice.
-- The restore path passes just the groups it inserted from an older archive.
CREATE FUNCTION public.classify_recording_group_sports(account_id uuid, group_ids uuid[])
RETURNS void LANGUAGE sql SET search_path = pg_catalog, pg_temp AS $$
    WITH classified AS (
        SELECT g.id, g.sport_type IS NOT NULL AND g.sport_type <> '' AND
               COALESCE(bool_and(a.sport_type_is_manual IS TRUE
                   AND NOT a.sport_conflict_pending
                   AND NOT EXISTS (SELECT FROM public.import_queue q
                       WHERE q.user_id = g.user_id AND q.queue_type = 'sport_conflict'
                         AND q.status = 'pending' AND q.metadata->>'activity_id' = a.id::text)
                   AND a.sport_type = g.sport_type
                   AND NULLIF(a.sub_type, '') IS NOT DISTINCT FROM NULLIF(g.sub_type, '')
                   AND a.is_indoor = g.is_indoor AND a.is_electric = g.is_electric
                   AND a.is_virtual = g.is_virtual)
                 FILTER (WHERE a.sport_type <> 'multisport' AND (a.parent_id IS NULL OR EXISTS (
                     SELECT FROM public.activity_fusion_memberships fm
                     WHERE fm.merged_id = a.parent_id AND fm.source_id = a.id AND fm.user_id = g.user_id))), false) AS chosen
        FROM public.recording_groups g
        LEFT JOIN public.recording_group_members m ON m.group_id = g.id
        LEFT JOIN public.activities a ON a.id = m.activity_id AND a.user_id = g.user_id
        WHERE (account_id IS NULL OR g.user_id = account_id)
          AND (group_ids IS NULL OR g.id = ANY(group_ids))
        GROUP BY g.id
    ), updated AS (
        UPDATE public.recording_groups g
        SET sport_choice = CASE WHEN c.chosen THEN 'chosen' ELSE 'auto' END,
            sport_type = CASE WHEN c.chosen THEN g.sport_type END,
            sub_type = CASE WHEN c.chosen THEN g.sub_type END,
            is_electric = c.chosen AND g.is_electric,
            is_indoor = c.chosen AND g.is_indoor,
            is_virtual = false
        FROM classified c WHERE g.id = c.id
        RETURNING g.id, g.user_id, g.sport_choice
    )
    UPDATE public.recording_group_members m
    SET sport_sync = 'matched',
        sport_baseline = public.recording_sport_snapshot(a.sport_type, a.sub_type, a.is_electric, a.is_indoor)
    FROM updated g, public.activities a
    WHERE m.group_id = g.id AND g.sport_choice = 'chosen'
      AND a.id = m.activity_id AND a.user_id = g.user_id
$$;
REVOKE ALL ON FUNCTION public.classify_recording_group_sports(uuid, uuid[]) FROM PUBLIC;
SELECT public.classify_recording_group_sports(NULL, NULL);

-- A restricted writer may remove a member via a cascading delete. It
-- cannot change the comparison state directly. Run after the deferred
-- primary selection has serialized membership changes on the group row.
CREATE FUNCTION public.reopen_recording_group_sports() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    affected uuid;
BEGIN
    IF TG_RELID <> 'public.recording_group_members'::regclass
       OR TG_WHEN <> 'AFTER' OR TG_LEVEL <> 'ROW' OR TG_OP NOT IN ('INSERT', 'DELETE', 'UPDATE') THEN
        RAISE EXCEPTION 'unexpected recording group sports trigger';
    END IF;
    IF TG_OP = 'UPDATE' THEN
        affected := NEW.group_id;
    ELSIF TG_OP = 'INSERT' THEN
        IF NEW.is_fused OR current_setting('skadia.restore_counting', true) = 'true' THEN
            RETURN NULL;
        END IF;
        affected := NEW.group_id;
    ELSE
        -- Undoing a fusion restores its sources without adding or removing
        -- an original recording. Keep their comparison state unchanged.
        IF OLD.is_fused AND current_setting('skadia.reverted_fusion', true) = OLD.activity_id::text THEN
            RETURN NULL;
        END IF;
        affected := OLD.group_id;
    END IF;
    UPDATE public.recording_group_members m SET sport_sync = 'new'
    FROM public.recording_groups g, public.activities a
    WHERE g.id = affected AND m.group_id = g.id AND m.sport_sync = 'open'
      AND a.id = m.activity_id AND a.user_id = g.user_id;
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION public.reopen_recording_group_sports() FROM PUBLIC;

CREATE CONSTRAINT TRIGGER trg_group_sports_reopen
    AFTER INSERT OR DELETE ON public.recording_group_members
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
    EXECUTE FUNCTION public.reopen_recording_group_sports();

-- An older merge moves the rows before it writes the winning primary.
-- The current writer then restores the matched members of the winning side.
CREATE FUNCTION public.move_recording_group_sport() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    NEW.sport_sync := 'new';
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION public.move_recording_group_sport() FROM PUBLIC;

CREATE TRIGGER trg_move_recording_group_sport
    BEFORE UPDATE OF group_id ON public.recording_group_members
    FOR EACH ROW WHEN (OLD.group_id IS DISTINCT FROM NEW.group_id)
    EXECUTE FUNCTION public.move_recording_group_sport();

CREATE CONSTRAINT TRIGGER trg_group_sports_reopen_on_move
    AFTER UPDATE OF group_id ON public.recording_group_members
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
    WHEN (OLD.group_id IS DISTINCT FROM NEW.group_id)
    EXECUTE FUNCTION public.reopen_recording_group_sports();

-- Older writers set the group sport first, even when confirming the same
-- value. Remember that choice before a subsequent merge can replace it.
CREATE FUNCTION public.remember_legacy_recording_sport() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
DECLARE
    -- Older servers also copy the group sport on a merge. For a recording
    -- already edited, the prior value is now unknown. An empty array can
    -- never match a four-field snapshot. A new explicit choice replaces it.
    edited_unknown_previous CONSTANT jsonb := '[]'::jsonb;
BEGIN
    UPDATE public.recording_group_members m
    SET sport_from_rule = false,
        sport_baseline = CASE
            WHEN m.sport_baseline <> public.recording_sport_snapshot(a.sport_type, a.sub_type, a.is_electric, a.is_indoor)
                THEN edited_unknown_previous
            ELSE public.recording_sport_snapshot(NEW.sport_type, NEW.sub_type, NEW.is_electric, NEW.is_indoor)
        END
    FROM public.activities a
    WHERE m.group_id = NEW.id AND a.id = m.activity_id AND a.user_id = NEW.user_id;
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION public.remember_legacy_recording_sport() FROM PUBLIC;

CREATE TRIGGER trg_remember_legacy_recording_sport
    AFTER UPDATE OF sport_type ON public.recording_groups
    FOR EACH ROW WHEN (NEW.sport_choice <> 'chosen' AND NEW.sport_type <> '')
    EXECUTE FUNCTION public.remember_legacy_recording_sport();

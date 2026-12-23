-- A leg of a multisport activity cannot also be a member of a recording group:
-- it would belong to two outings at once. The check runs at commit, so the
-- order of the writes in one transaction does not matter. Existing rows stay.
-- A fusion source points at its result through parent_id as well; it is no leg
-- (multisportParentIDSQL in the API uses the same rule).
CREATE FUNCTION public.skadia_reject_grouped_multisport_leg()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
    checked uuid := CASE WHEN TG_TABLE_NAME = 'activities'
        THEN (to_jsonb(NEW)->>'id')::uuid ELSE (to_jsonb(NEW)->>'activity_id')::uuid END;
BEGIN
    -- Serializes the two ways into this state: the writer of parent_id already
    -- holds this lock.
    PERFORM 1 FROM public.activities WHERE id = checked FOR NO KEY UPDATE;
    IF EXISTS (
        SELECT 1 FROM public.activities a
        JOIN public.recording_group_members m ON m.activity_id = a.id
        WHERE a.id = checked AND a.parent_id IS NOT NULL
          AND NOT EXISTS (SELECT 1 FROM public.activity_fusion_memberships fm
                          WHERE fm.merged_id = a.parent_id AND fm.source_id = a.id)
    ) THEN
        RAISE EXCEPTION 'a leg of a multisport activity cannot be a member of a recording group'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'multisport_leg_not_in_recording_group';
    END IF;
    RETURN NULL;
END;
$$;

CREATE CONSTRAINT TRIGGER trg_reject_leg_as_group_member
AFTER INSERT OR UPDATE OF activity_id ON public.recording_group_members
DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW EXECUTE FUNCTION public.skadia_reject_grouped_multisport_leg();

CREATE CONSTRAINT TRIGGER trg_reject_group_member_as_leg
AFTER UPDATE OF parent_id ON public.activities
DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW WHEN (NEW.parent_id IS NOT NULL AND NEW.parent_id IS DISTINCT FROM OLD.parent_id)
EXECUTE FUNCTION public.skadia_reject_grouped_multisport_leg();

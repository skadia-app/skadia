-- Recording groups: choose the primary recording by covered time and keep a
-- user's choice.
--
-- primary_choice records who chose primary_activity_id:
--   auto   - the automatic rule; it chooses again whenever a member joins or
--            leaves the group.
--   user   - the user (group page or a fusion into the group); the automatic
--            rule never replaces it while the recording is still a member.
--   legacy - the group existed before this column; its origin is unknown and
--            it is not chosen again automatically while the recording is
--            still a member.
-- Existing rows are backfilled with 'legacy' through the ADD COLUMN default;
-- new rows default to 'auto'. No existing primary_activity_id changes.

ALTER TABLE recording_groups
    ADD COLUMN primary_choice TEXT NOT NULL DEFAULT 'legacy'
    CONSTRAINT recording_groups_primary_choice_check
        CHECK (primary_choice IN ('auto', 'user', 'legacy'));

ALTER TABLE recording_groups
    ALTER COLUMN primary_choice SET DEFAULT 'auto';

-- Field richness of an activity summary: the number of optional summary
-- fields that are present. The group page shows this value, and the primary
-- rule below ranks by it, so both use this one definition.
CREATE OR REPLACE FUNCTION fn_recording_group_field_richness(
    p_avg_heart_rate    DOUBLE PRECISION,
    p_avg_power_w       DOUBLE PRECISION,
    p_has_gps           BOOLEAN,
    p_avg_temperature_c DOUBLE PRECISION,
    p_avg_cadence       DOUBLE PRECISION,
    p_elevation_gain_m  DOUBLE PRECISION
) RETURNS INTEGER
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT CASE WHEN p_avg_heart_rate IS NOT NULL THEN 1 ELSE 0 END
         + CASE WHEN p_avg_power_w IS NOT NULL THEN 1 ELSE 0 END
         + CASE WHEN p_has_gps THEN 1 ELSE 0 END
         + CASE WHEN p_avg_temperature_c IS NOT NULL THEN 1 ELSE 0 END
         + CASE WHEN p_avg_cadence IS NOT NULL THEN 1 ELSE 0 END
         + CASE WHEN p_elevation_gain_m IS NOT NULL THEN 1 ELSE 0 END
$$;

-- The automatic primary rule, the single implementation for every automatic
-- choice:
--   1. Covered time = ended_at - started_at (wall-clock span of the recording,
--      pauses included). Distance is deliberately not used: a recording that
--      bridges a pause with a straight line has the same span but a much
--      larger distance.
--   2. A member is eligible when its span is at least
--      max_span - max(10 % of max_span, 120 s). A member without a span is not
--      eligible, unless no member has one; then every member is eligible.
--   3. Among the eligible members: most field richness, then the longer span,
--      then the older row (created_at), then the id.
-- Known residual risk: the span includes standstill at the end. A recording
-- whose stop was forgotten after the activity has the longest span and wins,
-- as long as its route still covers the other members enough to be grouped.
CREATE OR REPLACE FUNCTION fn_recording_group_pick_primary(p_activity_ids UUID[])
RETURNS UUID
LANGUAGE sql STABLE AS $$
    WITH members AS (
        SELECT a.id,
               a.created_at,
               CASE WHEN a.started_at IS NOT NULL AND a.ended_at >= a.started_at
                    THEN EXTRACT(EPOCH FROM a.ended_at - a.started_at)
               END AS span_s,
               fn_recording_group_field_richness(
                   a.avg_heart_rate, a.avg_power_w, a.has_gps,
                   a.avg_temperature_c, a.avg_cadence, a.elevation_gain_m
               ) AS richness
          FROM activities a
         WHERE a.id = ANY(p_activity_ids)
    ), bound AS (
        SELECT MAX(span_s) AS max_span FROM members
    )
    SELECT m.id
      FROM members m
     CROSS JOIN bound b
     WHERE b.max_span IS NULL
        OR m.span_s >= b.max_span - GREATEST(0.10 * b.max_span, 120)
     ORDER BY m.richness DESC, m.span_s DESC NULLS LAST, m.created_at ASC, m.id ASC
     LIMIT 1
$$;

-- When the chosen recording is deleted, ON DELETE SET NULL clears
-- primary_activity_id. The earlier choice no longer exists, so the next
-- choice is automatic. Only a transition from a recording to NULL resets the
-- origin: a group inserted with a NULL primary (data import) keeps its
-- imported origin while the import restores the primary afterwards.
CREATE OR REPLACE FUNCTION fn_reset_group_primary_choice() RETURNS TRIGGER AS $$
BEGIN
    NEW.primary_choice := 'auto';
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_group_primary_choice_reset
    BEFORE UPDATE OF primary_activity_id ON recording_groups
    FOR EACH ROW
    WHEN (OLD.primary_activity_id IS NOT NULL AND NEW.primary_activity_id IS NULL)
    EXECUTE FUNCTION fn_reset_group_primary_choice();

-- Keeps is_group_secondary in sync and applies the automatic rule. The rule
-- chooses when
--   - the group has no primary (new group, or the primary was deleted),
--   - the primary is no longer a member (it left the group, e.g. as a fusion
--     source); the origin becomes 'auto',
--   - a member joins or leaves a group whose origin is 'auto', so an
--     automatic primary is always the rule's result for the current members.
-- 'user' and 'legacy' primaries stay while they are members.
--
-- Reverting a fusion into a group deletes the fusion result, which is the
-- group's 'user' primary; the reset trigger above makes the origin 'auto' and
-- the rule chooses among the remaining members. The primary and origin from
-- before the fusion are not restored: no stored state records them, and
-- keeping them would need new columns.
--
-- Concurrency: the function locks the group row before it counts the
-- members. Two transactions that change the members of one group therefore
-- run this function one after the other. The membership trigger is deferred
-- and fires at commit; under READ COMMITTED every statement below takes a new
-- snapshot, so the second transaction counts the members the first one
-- committed and chooses from all of them. Without the lock each transaction
-- chooses from its own snapshot, and two members could both end up not
-- secondary. All writers of group memberships use READ COMMITTED. Under
-- REPEATABLE READ or SERIALIZABLE the statements keep the transaction
-- snapshot: the second transaction then fails with a serialization error
-- when the first one changed the group row, and must be retried. FOR NO KEY
-- UPDATE is used because it does not conflict with the FOR KEY SHARE lock
-- that inserting a member takes on the group row through the foreign key;
-- FOR UPDATE would deadlock two parallel joins.
CREATE OR REPLACE FUNCTION fn_sync_group_secondary() RETURNS TRIGGER AS $$
DECLARE
    v_group_id UUID;
    v_primary UUID;
    v_choice TEXT;
    v_member_count INT;
    v_primary_is_member BOOLEAN;
    v_pick UUID;
BEGIN
    -- Guard against recursive calls (CASCADE and the UPDATE below can fire
    -- this trigger again).
    IF pg_trigger_depth() > 1 THEN
        RETURN COALESCE(NEW, OLD);
    END IF;

    IF TG_TABLE_NAME = 'recording_group_members' THEN
        IF TG_OP = 'DELETE' THEN
            v_group_id := OLD.group_id;
        ELSE
            v_group_id := NEW.group_id;
        END IF;
    ELSIF TG_TABLE_NAME = 'recording_groups' THEN
        v_group_id := NEW.id;
    END IF;

    -- Serialize concurrent membership changes of this group (see above). A
    -- group that no longer exists locks nothing; the count below is then 0
    -- and the dissolve branch is a no-op.
    PERFORM 1 FROM recording_groups WHERE id = v_group_id FOR NO KEY UPDATE;

    SELECT COUNT(*) INTO v_member_count
    FROM recording_group_members WHERE group_id = v_group_id;

    -- Fewer than 2 members: dissolve the group.
    IF v_member_count < 2 THEN
        UPDATE activities SET is_group_secondary = FALSE
        WHERE id IN (SELECT activity_id FROM recording_group_members WHERE group_id = v_group_id);
        DELETE FROM recording_groups WHERE id = v_group_id;
        RETURN COALESCE(NEW, OLD);
    END IF;

    SELECT primary_activity_id, primary_choice INTO v_primary, v_choice
    FROM recording_groups WHERE id = v_group_id;

    v_primary_is_member := v_primary IS NOT NULL AND EXISTS (
        SELECT 1 FROM recording_group_members
        WHERE group_id = v_group_id AND activity_id = v_primary
    );

    IF NOT v_primary_is_member
       OR (TG_TABLE_NAME = 'recording_group_members' AND TG_OP IN ('INSERT', 'DELETE') AND v_choice = 'auto') THEN
        SELECT fn_recording_group_pick_primary(array_agg(activity_id)) INTO v_pick
        FROM recording_group_members WHERE group_id = v_group_id;

        UPDATE recording_groups
           SET primary_activity_id = v_pick,
               primary_choice = CASE
                   WHEN v_primary IS NOT NULL AND NOT v_primary_is_member THEN 'auto'
                   ELSE primary_choice
               END
         WHERE id = v_group_id
           AND (primary_activity_id IS DISTINCT FROM v_pick
                OR (v_primary IS NOT NULL AND NOT v_primary_is_member));

        v_primary := v_pick;
    END IF;

    -- is_group_secondary for all members.
    UPDATE activities SET is_group_secondary = TRUE
    WHERE id IN (SELECT activity_id FROM recording_group_members WHERE group_id = v_group_id)
      AND id != v_primary;

    UPDATE activities SET is_group_secondary = FALSE
    WHERE id = v_primary;

    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

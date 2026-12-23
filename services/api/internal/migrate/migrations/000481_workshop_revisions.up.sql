-- Legacy writers may already hold activity and equipment locks. Record
-- affected owners without locking workshop_accounts until the transaction
-- finishes. The writer ID keeps concurrent transactions independent, even
-- when they invalidate the same account. No queue entry survives commit.
-- The trigger functions run with the privileges of their owner: requests may
-- write activities under a role that must not reach accounts or this queue.
CREATE TABLE workshop_invalidations (
    writer xid8 NOT NULL DEFAULT pg_current_xact_id(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    PRIMARY KEY (writer, user_id)
);
ALTER TABLE workshop_invalidations ENABLE ROW LEVEL SECURITY;
CREATE POLICY workshop_owner ON workshop_invalidations
    USING (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid);

CREATE FUNCTION workshop_flush_revisions() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    owner_id uuid;
BEGIN
    -- Drain the whole transaction in deterministic lock order, even when
    -- multiple statements visited the accounts in opposite orders.
    FOR owner_id IN
        WITH pending AS (
            DELETE FROM workshop_invalidations WHERE writer = NEW.writer RETURNING user_id
        ) SELECT user_id FROM pending ORDER BY user_id
    LOOP
        UPDATE workshop_accounts SET revision = revision + 1 WHERE user_id = owner_id;
    END LOOP;
    RETURN NULL;
END $$;

CREATE CONSTRAINT TRIGGER workshop_flush_revisions
    AFTER INSERT ON workshop_invalidations DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION workshop_flush_revisions();

-- Ignore cascades from a deleted user. Resolve the workshop account only
-- at flush time so a first preview can start while a source write is open.
CREATE FUNCTION workshop_invalidate(owners uuid[]) RETURNS void LANGUAGE sql AS $$
    INSERT INTO workshop_invalidations (user_id)
    SELECT id FROM users WHERE id = ANY(owners)
    ON CONFLICT DO NOTHING
$$;
-- Only the triggers may name owners; nobody invalidates a foreign account.
REVOKE ALL ON FUNCTION workshop_invalidate(uuid[]) FROM PUBLIC;

-- Collapse bulk inserts, deletes and updates to distinct owners. Include
-- both sides of ownership changes and new rows that a preview never saw.
CREATE FUNCTION workshop_invalidate_statement() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        PERFORM workshop_invalidate(ARRAY(
            SELECT user_id FROM old_rows UNION SELECT user_id FROM new_rows
        ));
    ELSE
        PERFORM workshop_invalidate(ARRAY(SELECT DISTINCT user_id FROM changed_rows));
    END IF;
    RETURN NULL;
END $$;

DO $$
DECLARE
    source text;
BEGIN
    FOREACH source IN ARRAY ARRAY[
        'activities', 'activity_gear_assignments', 'automation_rules', 'gear_rule_action_state',
        'gear', 'gear_components', 'gear_component_swap_events', 'gear_documents',
        'gear_schema_definitions', 'chain_rotation_groups'
    ] LOOP
        EXECUTE format('CREATE TRIGGER workshop_insert AFTER INSERT ON %I
            REFERENCING NEW TABLE AS changed_rows
            FOR EACH STATEMENT EXECUTE FUNCTION workshop_invalidate_statement()', source);
        EXECUTE format('CREATE TRIGGER workshop_delete AFTER DELETE ON %I
            REFERENCING OLD TABLE AS changed_rows
            FOR EACH STATEMENT EXECUTE FUNCTION workshop_invalidate_statement()', source);
        IF source <> 'activities' THEN
            EXECUTE format('CREATE TRIGGER workshop_update AFTER UPDATE ON %I
                REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
                FOR EACH STATEMENT EXECUTE FUNCTION workshop_invalidate_statement()', source);
        END IF;
    END LOOP;
END $$;

-- Ownerless history rows inherit the same ownership as the corresponding
-- legacy readers. If a parent has already cascaded away, its own trigger
-- invalidates that owner.
CREATE FUNCTION workshop_invalidate_row() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    CASE TG_TABLE_NAME
        WHEN 'activities' THEN
            PERFORM workshop_invalidate(ARRAY[OLD.user_id, NEW.user_id]);
        WHEN 'bike_setups' THEN
            PERFORM workshop_invalidate(ARRAY(
                SELECT user_id FROM gear WHERE id IN (OLD.gear_id, NEW.gear_id)
            ));
        WHEN 'chain_rotation_members' THEN
            PERFORM workshop_invalidate(ARRAY(
                SELECT user_id FROM chain_rotation_groups WHERE id IN (OLD.group_id, NEW.group_id)
            ));
        ELSE
            PERFORM workshop_invalidate(ARRAY(
                SELECT user_id FROM gear_components WHERE id IN (OLD.component_id, NEW.component_id)
            ));
    END CASE;
    RETURN NULL;
END $$;

DO $$
DECLARE
    source text;
BEGIN
    FOREACH source IN ARRAY ARRAY[
        'component_assignments', 'gear_service_events', 'gear_service_intervals',
        'chain_rotation_members', 'bike_setups'
    ] LOOP
        EXECUTE format('CREATE TRIGGER workshop_source AFTER INSERT OR UPDATE OR DELETE ON %I
            FOR EACH ROW EXECUTE FUNCTION workshop_invalidate_row()', source);
    END LOOP;
END $$;

-- Avoid collecting two copies of wide activity rows on every metadata
-- update. Compare effective metrics, session membership, rule handoff
-- state and the title previews show, after BEFORE triggers, including
-- changes to and from NULL.
CREATE TRIGGER workshop_update AFTER UPDATE ON activities FOR EACH ROW WHEN (
    ROW(OLD.id, OLD.user_id, OLD.parent_id, OLD.is_group_secondary,
        OLD.started_at, OLD.ended_at, OLD.sport_type, OLD.sub_type,
        OLD.is_indoor, OLD.is_virtual, OLD.is_manual_entry,
        OLD.distance_m, OLD.moving_time_s, OLD.elapsed_time_s,
        OLD.elevation_gain_m, OLD.elevation_loss_m, OLD.exclude_lift_subtraction,
        OLD.lift_distance_m, OLD.lift_ascent_m, OLD.lift_descent_m,
        OLD.rule_pending_gear_ids, OLD.rule_gear_handoff_until,
        OLD.rule_unavailable_sources, OLD.import_pending_hash, OLD.title)
    IS DISTINCT FROM
    ROW(NEW.id, NEW.user_id, NEW.parent_id, NEW.is_group_secondary,
        NEW.started_at, NEW.ended_at, NEW.sport_type, NEW.sub_type,
        NEW.is_indoor, NEW.is_virtual, NEW.is_manual_entry,
        NEW.distance_m, NEW.moving_time_s, NEW.elapsed_time_s,
        NEW.elevation_gain_m, NEW.elevation_loss_m, NEW.exclude_lift_subtraction,
        NEW.lift_distance_m, NEW.lift_ascent_m, NEW.lift_descent_m,
        NEW.rule_pending_gear_ids, NEW.rule_gear_handoff_until,
        NEW.rule_unavailable_sources, NEW.import_pending_hash, NEW.title)
) EXECUTE FUNCTION workshop_invalidate_row();

-- Rule application jobs use text IDs, including non-account jobs. Only
-- changes to the running set affect pending assignments.
CREATE FUNCTION workshop_invalidate_rule_job() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    previous_id text;
    current_id text;
BEGIN
    IF OLD.status = 'running' AND OLD.job_type IN ('apply_rules', 'rule_apply') THEN
        previous_id := OLD.user_id;
    END IF;
    IF NEW.status = 'running' AND NEW.job_type IN ('apply_rules', 'rule_apply') THEN
        current_id := NEW.user_id;
    END IF;
    IF previous_id IS NOT DISTINCT FROM current_id AND
        (previous_id IS NULL OR (OLD.job_type, OLD.entity_id) IS NOT DISTINCT FROM (NEW.job_type, NEW.entity_id)) THEN
        RETURN NULL;
    END IF;
    PERFORM workshop_invalidate(ARRAY(
        SELECT id::uuid FROM unnest(ARRAY[previous_id, current_id]) AS u(id)
        WHERE pg_input_is_valid(id, 'uuid')
    ));
    RETURN NULL;
END $$;
CREATE TRIGGER workshop_source AFTER INSERT OR DELETE OR UPDATE OF job_type, status, user_id, entity_id ON background_jobs
    FOR EACH ROW EXECUTE FUNCTION workshop_invalidate_rule_job();

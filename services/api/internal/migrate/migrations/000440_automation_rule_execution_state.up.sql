ALTER TABLE automation_rules ADD COLUMN gear_delivery_digest bytea
    CHECK (octet_length(gear_delivery_digest) = 32);

-- An edit followed by a revert must not silently restore a previous consent.
CREATE FUNCTION revoke_changed_gear_delivery() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.gear_delivery_digest := NULL;
    RETURN NEW;
END $$;
CREATE TRIGGER revoke_changed_gear_delivery BEFORE UPDATE ON automation_rules
FOR EACH ROW WHEN (OLD.gear_delivery_digest IS NOT NULL AND
    ROW(OLD.id, OLD.user_id, OLD.name, OLD.priority, OLD.stop_on_match, OLD.apply_retroactively,
        OLD.trigger_event, OLD.conditions_logic, OLD.conditions, OLD.condition_groups, OLD.branches, OLD.actions)
    IS DISTINCT FROM
    ROW(NEW.id, NEW.user_id, NEW.name, NEW.priority, NEW.stop_on_match, NEW.apply_retroactively,
        NEW.trigger_event, NEW.conditions_logic, NEW.conditions, NEW.condition_groups, NEW.branches, NEW.actions))
EXECUTE FUNCTION revoke_changed_gear_delivery();

ALTER TABLE activities
    ADD COLUMN rule_unavailable_sources text[] NOT NULL DEFAULT '{}'
        CHECK (array_position(rule_unavailable_sources, NULL) IS NULL AND
               rule_unavailable_sources <@ ARRAY['light','recorder','sensors','laps','segments',
                    'weather','load','geo','lift','totals','stage1','stream','track','gear','processing',
                    'ascents','stops','intervals','summits','borders','surfaces']::text[]),
    ADD COLUMN rule_gear_handoff_until timestamptz,
    ADD COLUMN rule_pending_gear_ids uuid[] NOT NULL DEFAULT '{}'
        CHECK (array_position(rule_pending_gear_ids, NULL) IS NULL);
CREATE INDEX activities_pending_rule_gear ON activities(user_id)
    WHERE cardinality(rule_pending_gear_ids) > 0;

-- Only bridge the gap between storing the file identity and acquiring
-- the session lock for post-processing. A resumed upload renews this
-- deadline even when it reasserts the same hash.
CREATE FUNCTION mark_rule_gear_handoff() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.rule_gear_handoff_until := CASE WHEN NEW.import_pending_hash IS NOT NULL
        THEN clock_timestamp() + interval '5 minutes' END;
    RETURN NEW;
END $$;
CREATE TRIGGER mark_rule_gear_handoff BEFORE INSERT OR UPDATE OF import_pending_hash
    ON activities FOR EACH ROW EXECUTE FUNCTION mark_rule_gear_handoff();

-- A direct primary assignment or removal resolves an earlier lookup error.
-- During import, register displaced and newly assigned equipment atomically
-- so that finalization sees the full set, including the first assignment.
CREATE FUNCTION register_import_gear_assignment() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    affected uuid[];
    owner_id uuid;
    act_id uuid;
    primary_changed boolean;
BEGIN
    IF TG_OP = 'DELETE' THEN
        owner_id := OLD.user_id;
        act_id := OLD.activity_id;
        primary_changed := OLD.role_key = 'primary';
    ELSE
        owner_id := NEW.user_id;
        act_id := NEW.activity_id;
        primary_changed := NEW.role_key = 'primary' OR (TG_OP = 'UPDATE' AND OLD.role_key = 'primary');
    END IF;
    IF primary_changed THEN
        UPDATE activities SET rule_unavailable_sources = array_remove(rule_unavailable_sources, 'gear')
        WHERE id = act_id AND user_id = owner_id AND 'gear' = ANY(rule_unavailable_sources);
    END IF;
    SELECT a.rule_pending_gear_ids INTO affected
    FROM activities a
    WHERE a.id = act_id AND a.user_id = owner_id
      AND (a.rule_gear_handoff_until > clock_timestamp() OR 'processing' = ANY(a.rule_unavailable_sources))
    FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    IF TG_OP <> 'DELETE' THEN
        affected := array_append(affected, NEW.gear_id);
    END IF;
    IF TG_OP <> 'INSERT' THEN
        affected := array_append(affected, OLD.gear_id);
    END IF;
    PERFORM id FROM gear WHERE user_id = owner_id AND id = ANY(affected)
        ORDER BY id FOR NO KEY UPDATE;
    UPDATE activities SET rule_pending_gear_ids = ARRAY(
        SELECT DISTINCT id FROM unnest(affected) AS u(id) ORDER BY id
    ) WHERE id = act_id AND user_id = owner_id;
    RETURN NULL;
END $$;
CREATE TRIGGER register_import_gear_assignment
    AFTER INSERT OR UPDATE OF gear_id, role_key OR DELETE ON activity_gear_assignments
    FOR EACH ROW EXECUTE FUNCTION register_import_gear_assignment();

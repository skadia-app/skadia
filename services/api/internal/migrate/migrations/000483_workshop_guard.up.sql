-- Take the shared side of the workshop writer lock before checking takeover.
-- A legacy client may already hold a domain row, so never wait for the
-- exclusive side here. While another writer holds it, an account that has
-- not switched only has to retry (SK423); a switched account needs the
-- workshop either way (SK409).
CREATE FUNCTION workshop_require_legacy(owner_id uuid) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    active boolean;
BEGIN
    IF owner_id IS NULL OR current_setting('skadia.workshop_projection_owner',true) = owner_id::text THEN
        RETURN;
    END IF;
    IF NOT pg_try_advisory_xact_lock_shared(hashtextextended('workshop:' || owner_id::text,0)) THEN
        IF EXISTS (SELECT FROM workshop_accounts WHERE user_id = owner_id AND taken_over_at IS NOT NULL) THEN
            RAISE EXCEPTION 'workshop_preview_required' USING ERRCODE = 'SK409';
        END IF;
        RAISE EXCEPTION 'workshop_busy' USING ERRCODE = 'SK423';
    END IF;
    SELECT taken_over_at IS NOT NULL INTO active
    FROM workshop_accounts WHERE user_id = owner_id FOR KEY SHARE;
    IF active THEN
        RAISE EXCEPTION 'workshop_preview_required' USING ERRCODE = 'SK409';
    END IF;
END $$;

-- Pending suggestions may still arrive, change or be rejected; rejecting
-- suggested gear also releases the parts suggested for it. Confirming them
-- changes the inventory and must use the journal, which also keeps every
-- recorded detail. Derived totals and links to other records do not.
CREATE FUNCTION workshop_guard_history() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    owners uuid[];
    owner_id uuid;
BEGIN
    IF TG_TABLE_NAME IN ('gear','gear_components') THEN
        IF (TG_OP = 'INSERT' AND NEW.review_status = 'pending_review')
           OR (TG_OP = 'DELETE' AND OLD.review_status = 'pending_review') THEN
            RETURN coalesce(NEW,OLD);
        END IF;
        IF TG_OP = 'UPDATE' THEN
            IF OLD.review_status = 'pending_review' AND NEW.review_status = 'pending_review'
               AND (OLD.id,OLD.user_id) IS NOT DISTINCT FROM (NEW.id,NEW.user_id) THEN
                RETURN NEW;
            END IF;
            IF TG_TABLE_NAME = 'gear' THEN
                IF (OLD.id,OLD.user_id,OLD.review_status,OLD.status,OLD.is_retired,OLD.retired_at,
                    OLD.type,OLD.scope,OLD.sub_type,OLD.purchased_at,OLD.purchase_date,OLD.purchase_price,OLD.currency,
                    OLD.name,OLD.brand,OLD.model,OLD.notes,OLD.weight_g,OLD.attributes,OLD.modifiers,OLD.applicable_sport_predicates)
                   IS NOT DISTINCT FROM
                   (NEW.id,NEW.user_id,NEW.review_status,NEW.status,NEW.is_retired,NEW.retired_at,
                    NEW.type,NEW.scope,NEW.sub_type,NEW.purchased_at,NEW.purchase_date,NEW.purchase_price,NEW.currency,
                    NEW.name,NEW.brand,NEW.model,NEW.notes,NEW.weight_g,NEW.attributes,NEW.modifiers,NEW.applicable_sport_predicates) THEN
                    RETURN NEW;
                END IF;
            ELSIF (OLD.id,OLD.user_id,OLD.review_status,OLD.status,OLD.is_retired,OLD.installed_at,OLD.removed_at,
                   OLD.gear_id,OLD.parent_component_id,OLD.slot_key,OLD.type,OLD.type_key,OLD.preset_gear_type_key,
                   OLD.purchase_date,OLD.purchase_price,
                   OLD.name,OLD.brand,OLD.model,OLD.notes,OLD.weight_g,OLD.attributes,OLD.serial_number)
                  IS NOT DISTINCT FROM
                  (NEW.id,NEW.user_id,NEW.review_status,NEW.status,NEW.is_retired,NEW.installed_at,NEW.removed_at,
                   NEW.gear_id,NEW.parent_component_id,NEW.slot_key,NEW.type,NEW.type_key,NEW.preset_gear_type_key,
                   NEW.purchase_date,NEW.purchase_price,
                   NEW.name,NEW.brand,NEW.model,NEW.notes,NEW.weight_g,NEW.attributes,NEW.serial_number) THEN
                RETURN NEW;
            END IF;
        END IF;
    END IF;
    CASE TG_TABLE_NAME
        WHEN 'chain_rotation_members' THEN
            owners := ARRAY(SELECT user_id FROM chain_rotation_groups WHERE id IN (OLD.group_id,NEW.group_id));
        WHEN 'gear_service_events','gear_service_intervals','component_assignments' THEN
            owners := ARRAY(SELECT user_id FROM gear_components WHERE id IN (OLD.component_id,NEW.component_id));
        ELSE
            owners := ARRAY[OLD.user_id,NEW.user_id];
    END CASE;
    -- The user is already gone during cascading account deletion.
    FOR owner_id IN SELECT id FROM users WHERE id = ANY(owners) LOOP
        PERFORM workshop_require_legacy(owner_id);
    END LOOP;
    RETURN coalesce(NEW,OLD);
END $$;

CREATE TRIGGER workshop_guard BEFORE INSERT OR UPDATE OR DELETE ON gear
    FOR EACH ROW EXECUTE FUNCTION workshop_guard_history();
-- Runs after workshop_component_identity has resolved legacy owner IDs.
CREATE TRIGGER workshop_guard BEFORE INSERT OR UPDATE OR DELETE ON gear_components
    FOR EACH ROW EXECUTE FUNCTION workshop_guard_history();
CREATE TRIGGER workshop_guard BEFORE INSERT OR UPDATE OR DELETE ON gear_component_swap_events
    FOR EACH ROW EXECUTE FUNCTION workshop_guard_history();
CREATE TRIGGER workshop_guard BEFORE INSERT OR UPDATE OR DELETE ON gear_service_intervals
    FOR EACH ROW EXECUTE FUNCTION workshop_guard_history();
CREATE TRIGGER workshop_guard BEFORE INSERT OR UPDATE OR DELETE ON gear_service_events
    FOR EACH ROW EXECUTE FUNCTION workshop_guard_history();
CREATE TRIGGER workshop_guard BEFORE INSERT OR UPDATE OR DELETE ON chain_rotation_groups
    FOR EACH ROW EXECUTE FUNCTION workshop_guard_history();
CREATE TRIGGER workshop_guard BEFORE INSERT OR DELETE OR UPDATE OF
    id,group_id,component_id,position,is_active,last_swapped_at ON chain_rotation_members
    FOR EACH ROW EXECUTE FUNCTION workshop_guard_history();
CREATE TRIGGER workshop_guard BEFORE INSERT OR DELETE OR UPDATE OF
    id,component_id,gear_id,installed_at,removed_at ON component_assignments
    FOR EACH ROW EXECUTE FUNCTION workshop_guard_history();

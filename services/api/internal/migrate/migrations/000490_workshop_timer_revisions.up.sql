-- Operating hours prefer the device timer, so a changed timer invalidates
-- open previews like the other metrics.
DROP TRIGGER workshop_update ON activities;
CREATE TRIGGER workshop_update AFTER UPDATE ON activities FOR EACH ROW WHEN (
    ROW(OLD.id, OLD.user_id, OLD.parent_id, OLD.is_group_secondary,
        OLD.started_at, OLD.ended_at, OLD.sport_type, OLD.sub_type,
        OLD.is_indoor, OLD.is_virtual, OLD.is_manual_entry,
        OLD.distance_m, OLD.moving_time_s, OLD.elapsed_time_s, OLD.timer_time_s,
        OLD.elevation_gain_m, OLD.elevation_loss_m, OLD.exclude_lift_subtraction,
        OLD.lift_distance_m, OLD.lift_ascent_m, OLD.lift_descent_m,
        OLD.rule_pending_gear_ids, OLD.rule_gear_handoff_until,
        OLD.rule_unavailable_sources, OLD.import_pending_hash, OLD.title)
    IS DISTINCT FROM
    ROW(NEW.id, NEW.user_id, NEW.parent_id, NEW.is_group_secondary,
        NEW.started_at, NEW.ended_at, NEW.sport_type, NEW.sub_type,
        NEW.is_indoor, NEW.is_virtual, NEW.is_manual_entry,
        NEW.distance_m, NEW.moving_time_s, NEW.elapsed_time_s, NEW.timer_time_s,
        NEW.elevation_gain_m, NEW.elevation_loss_m, NEW.exclude_lift_subtraction,
        NEW.lift_distance_m, NEW.lift_ascent_m, NEW.lift_descent_m,
        NEW.rule_pending_gear_ids, NEW.rule_gear_handoff_until,
        NEW.rule_unavailable_sources, NEW.import_pending_hash, NEW.title)
) EXECUTE FUNCTION workshop_invalidate_row();

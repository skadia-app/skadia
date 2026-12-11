-- Restore the pre-origin state: the trigger function exactly as created by
-- the recording groups migration, without the origin column and the rule
-- functions.
--
-- Down drops primary_choice. Running up again backfills every existing group
-- as 'legacy', so the 'auto' and 'user' origins recorded before are lost.

DROP TRIGGER IF EXISTS trg_group_primary_choice_reset ON recording_groups;
DROP FUNCTION IF EXISTS fn_reset_group_primary_choice();

CREATE OR REPLACE FUNCTION fn_sync_group_secondary() RETURNS TRIGGER AS $$
DECLARE
    v_group_id UUID;
    v_primary UUID;
    v_member_count INT;
BEGIN
    -- Guard gegen rekursive Trigger-Aufrufe (CASCADE kann denselben Trigger feuern)
    IF pg_trigger_depth() > 1 THEN
        RETURN COALESCE(NEW, OLD);
    END IF;

    -- Bestimme die betroffene Gruppe
    IF TG_TABLE_NAME = 'recording_group_members' THEN
        IF TG_OP = 'DELETE' THEN
            v_group_id := OLD.group_id;
        ELSE
            v_group_id := NEW.group_id;
        END IF;
    ELSIF TG_TABLE_NAME = 'recording_groups' THEN
        v_group_id := NEW.id;
    END IF;

    -- Zähle verbleibende Mitglieder
    SELECT COUNT(*) INTO v_member_count
    FROM recording_group_members WHERE group_id = v_group_id;

    -- Weniger als 2 Mitglieder → Gruppe auflösen
    IF v_member_count < 2 THEN
        UPDATE activities SET is_group_secondary = FALSE
        WHERE id IN (SELECT activity_id FROM recording_group_members WHERE group_id = v_group_id);
        DELETE FROM recording_groups WHERE id = v_group_id;
        RETURN COALESCE(NEW, OLD);
    END IF;

    -- Primäre Aktivität bestimmen
    SELECT primary_activity_id INTO v_primary
    FROM recording_groups WHERE id = v_group_id;

    -- Falls primary NULL (z.B. nach ON DELETE SET NULL) → neu wählen
    IF v_primary IS NULL THEN
        SELECT rgm.activity_id INTO v_primary
        FROM recording_group_members rgm
        JOIN activities a ON a.id = rgm.activity_id
        WHERE rgm.group_id = v_group_id
        ORDER BY (
            CASE WHEN a.avg_heart_rate IS NOT NULL THEN 1 ELSE 0 END +
            CASE WHEN a.avg_power_w IS NOT NULL THEN 1 ELSE 0 END +
            CASE WHEN a.has_gps THEN 1 ELSE 0 END +
            CASE WHEN a.avg_temperature_c IS NOT NULL THEN 1 ELSE 0 END +
            CASE WHEN a.avg_cadence IS NOT NULL THEN 1 ELSE 0 END +
            CASE WHEN a.elevation_gain_m IS NOT NULL THEN 1 ELSE 0 END
        ) DESC, a.created_at ASC
        LIMIT 1;

        UPDATE recording_groups SET primary_activity_id = v_primary WHERE id = v_group_id;
    END IF;

    -- is_group_secondary für alle Mitglieder setzen
    UPDATE activities SET is_group_secondary = TRUE
    WHERE id IN (SELECT activity_id FROM recording_group_members WHERE group_id = v_group_id)
      AND id != v_primary;

    UPDATE activities SET is_group_secondary = FALSE
    WHERE id = v_primary;

    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

DROP FUNCTION IF EXISTS fn_recording_group_pick_primary(UUID[]);
DROP FUNCTION IF EXISTS fn_recording_group_field_richness(
    DOUBLE PRECISION, DOUBLE PRECISION, BOOLEAN,
    DOUBLE PRECISION, DOUBLE PRECISION, DOUBLE PRECISION
);

ALTER TABLE recording_groups DROP COLUMN IF EXISTS primary_choice;

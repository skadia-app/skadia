-- Identical view columns and grants let older readers use the new settings.
-- Take both write locks before converting any old exclusions.
ALTER TABLE public.activities
    ADD COLUMN exclude_from_totals   boolean NOT NULL DEFAULT false,
    ADD COLUMN exclude_from_load     boolean NOT NULL DEFAULT false,
    ADD COLUMN exclude_from_records  boolean NOT NULL DEFAULT false,
    ADD COLUMN exclude_from_segments boolean NOT NULL DEFAULT false,
    ADD COLUMN exclude_from_places   boolean NOT NULL DEFAULT false,
    ADD COLUMN exclude_from_gear     boolean NOT NULL DEFAULT false;
LOCK TABLE public.best_effort_exclusions IN SHARE ROW EXCLUSIVE MODE;

-- UPDATE OF also catches an explicit write of the old value. A newer writer
-- may have changed the individual settings in the meantime. On INSERT only
-- expand a legacy exclusion if all five areas still have their defaults.
-- The importer resolves explicit false values before inserting a mixed row.
CREATE FUNCTION public.counting_from_legacy_stats() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF TG_OP = 'UPDATE' OR (NEW.exclude_from_stats AND NOT (
        NEW.exclude_from_totals OR NEW.exclude_from_load OR NEW.exclude_from_records
        OR NEW.exclude_from_segments OR NEW.exclude_from_places
    )) THEN
        NEW.exclude_from_totals   := NEW.exclude_from_stats;
        NEW.exclude_from_load     := NEW.exclude_from_stats;
        NEW.exclude_from_records  := NEW.exclude_from_stats;
        NEW.exclude_from_segments := NEW.exclude_from_stats;
        NEW.exclude_from_places   := NEW.exclude_from_stats;
    END IF;
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION public.counting_from_legacy_stats() FROM PUBLIC;
CREATE TRIGGER counting_from_legacy_stats BEFORE INSERT OR UPDATE OF exclude_from_stats ON public.activities
    FOR EACH ROW EXECUTE FUNCTION public.counting_from_legacy_stats();

-- Older servers copy the legacy flag when splitting an activity. Run after
-- counting_from_legacy_stats on INSERT. Assigning NEW does not fire UPDATE OF
-- exclude_from_stats, so a change to totals leaves the other areas alone.
CREATE FUNCTION public.counting_to_legacy_stats() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    NEW.exclude_from_stats := NEW.exclude_from_totals;
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION public.counting_to_legacy_stats() FROM PUBLIC;
CREATE TRIGGER counting_to_legacy_stats BEFORE INSERT OR UPDATE OF exclude_from_totals ON public.activities
    FOR EACH ROW WHEN (NEW.exclude_from_stats IS DISTINCT FROM NEW.exclude_from_totals)
    EXECUTE FUNCTION public.counting_to_legacy_stats();

-- Use the same translation for existing and incoming rows. The statistics
-- backfill changes no results and does not invalidate stored counts.
ALTER TABLE public.activities DISABLE TRIGGER trg_activities_updated_at;
UPDATE public.activities SET exclude_from_stats = true WHERE exclude_from_stats;

CREATE OR REPLACE TRIGGER counting_changes_update AFTER UPDATE ON public.activities FOR EACH ROW WHEN (
    ROW(OLD.exclude_from_totals, OLD.exclude_from_load, OLD.exclude_from_records, OLD.exclude_from_segments,
        OLD.exclude_from_places, OLD.exclude_from_heatmap, OLD.exclude_from_gear, OLD.is_group_secondary,
        OLD.parent_id, OLD.started_at, OLD.timezone, OLD.visibility, OLD.is_virtual)
    IS DISTINCT FROM
    ROW(NEW.exclude_from_totals, NEW.exclude_from_load, NEW.exclude_from_records, NEW.exclude_from_segments,
        NEW.exclude_from_places, NEW.exclude_from_heatmap, NEW.exclude_from_gear, NEW.is_group_secondary,
        NEW.parent_id, NEW.started_at, NEW.timezone, NEW.visibility, NEW.is_virtual)
) EXECUTE FUNCTION public.counting_changes_from_activity();

-- A former blanket best-effort exclusion also affects other records now.
-- Queue that change through the normal trigger. Keep category exclusions.
WITH blanket AS (
    DELETE FROM public.best_effort_exclusions WHERE category = '__all__'
    RETURNING activity_id, user_id
)
UPDATE public.activities a SET exclude_from_records = true
FROM blanket b
WHERE a.id = b.activity_id AND a.user_id = b.user_id AND NOT a.exclude_from_records;
ALTER TABLE public.activities ENABLE TRIGGER trg_activities_updated_at;

-- During rollout old writers can still insert a blanket exclusion. Let the
-- row pass its ownership and policy checks before consuming it. There is no
-- reverse write to the legacy table.
CREATE FUNCTION public.counting_from_legacy_records() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    UPDATE public.activities SET exclude_from_records = true
    WHERE id = NEW.activity_id AND user_id = NEW.user_id AND NOT exclude_from_records;
    DELETE FROM public.best_effort_exclusions
    WHERE user_id = NEW.user_id AND activity_id = NEW.activity_id AND category = NEW.category;
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION public.counting_from_legacy_records() FROM PUBLIC;
CREATE TRIGGER counting_from_legacy_records AFTER INSERT ON public.best_effort_exclusions
    FOR EACH ROW WHEN (NEW.category = '__all__') EXECUTE FUNCTION public.counting_from_legacy_records();

-- Gear exclusions also invalidate open workshop previews.
CREATE OR REPLACE TRIGGER workshop_update AFTER UPDATE ON public.activities FOR EACH ROW WHEN (
    ROW(OLD.id, OLD.user_id, OLD.parent_id, OLD.is_group_secondary, OLD.exclude_from_gear,
        OLD.started_at, OLD.ended_at, OLD.sport_type, OLD.sub_type,
        OLD.is_indoor, OLD.is_virtual, OLD.is_manual_entry,
        OLD.distance_m, OLD.moving_time_s, OLD.elapsed_time_s, OLD.timer_time_s,
        OLD.elevation_gain_m, OLD.elevation_loss_m, OLD.exclude_lift_subtraction,
        OLD.lift_distance_m, OLD.lift_ascent_m, OLD.lift_descent_m,
        OLD.rule_pending_gear_ids, OLD.rule_gear_handoff_until,
        OLD.rule_unavailable_sources, OLD.import_pending_hash, OLD.title)
    IS DISTINCT FROM
    ROW(NEW.id, NEW.user_id, NEW.parent_id, NEW.is_group_secondary, NEW.exclude_from_gear,
        NEW.started_at, NEW.ended_at, NEW.sport_type, NEW.sub_type,
        NEW.is_indoor, NEW.is_virtual, NEW.is_manual_entry,
        NEW.distance_m, NEW.moving_time_s, NEW.elapsed_time_s, NEW.timer_time_s,
        NEW.elevation_gain_m, NEW.elevation_loss_m, NEW.exclude_lift_subtraction,
        NEW.lift_distance_m, NEW.lift_ascent_m, NEW.lift_descent_m,
        NEW.rule_pending_gear_ids, NEW.rule_gear_handoff_until,
        NEW.rule_unavailable_sources, NEW.import_pending_hash, NEW.title)
) EXECUTE FUNCTION public.workshop_invalidate_row();

-- Keep the indexed fusion lookups and all downstream views in place.
CREATE OR REPLACE VIEW public.skadia_activity_recordings
WITH (security_invoker = true) AS
SELECT a.id AS activity_id,
       a.user_id,
       COALESCE(parent.id, a.id) AS top_id,
       a.is_group_secondary OR COALESCE(parent.is_group_secondary, false) AS is_secondary,
       a.exclude_from_totals OR COALESCE(parent.exclude_from_totals, false) AS excluded_totals,
       a.exclude_from_load OR COALESCE(parent.exclude_from_load, false) AS excluded_load,
       a.exclude_from_records OR COALESCE(parent.exclude_from_records, false) AS excluded_records,
       a.exclude_from_segments OR COALESCE(parent.exclude_from_segments, false) AS excluded_segments,
       a.exclude_from_places OR COALESCE(parent.exclude_from_places, false) AS excluded_places,
       a.exclude_from_heatmap OR COALESCE(parent.exclude_from_heatmap AND NOT parent.is_virtual, false) AS excluded_heatmap,
       a.exclude_from_gear OR COALESCE(parent.exclude_from_gear, false) AS excluded_gear
FROM public.activities a
LEFT JOIN public.activities parent ON parent.id = a.parent_id AND parent.user_id IS NOT DISTINCT FROM a.user_id
CROSS JOIN LATERAL (
    SELECT bool_or(part.parent_id = fm.merged_id
                   OR (part.parent_id IS NULL AND NOT (merged.is_group_secondary AND EXISTS (
                       SELECT 1 FROM public.recording_group_members sm
                       JOIN public.recording_group_members mm ON mm.group_id = sm.group_id
                       WHERE sm.activity_id = part.id AND mm.activity_id = merged.id
                   )))) AS hidden
    FROM (VALUES (a.id, a.parent_id), (parent.id, parent.parent_id)) AS part(id, parent_id)
    JOIN public.activity_fusion_memberships fm ON fm.source_id = part.id AND fm.user_id IS NOT DISTINCT FROM a.user_id
    JOIN public.activities merged ON merged.id = fm.merged_id AND merged.user_id IS NOT DISTINCT FROM a.user_id
) merge
WHERE merge.hidden IS NOT TRUE;

CREATE OR REPLACE VIEW public.skadia_activity_contributions
WITH (security_invoker = true) AS
SELECT r.activity_id,
       r.user_id,
       NOT (r.excluded_places OR COALESCE(main.exclude_from_places, false)
            OR COALESCE(main_whole.exclude_from_places, false)) AS in_places,
       NOT (r.excluded_segments OR COALESCE(main.exclude_from_segments, false)
            OR COALESCE(main_whole.exclude_from_segments, false)) AS in_segments,
       COALESCE(main.id, r.activity_id) AS main_activity_id,
       r.top_id,
       NOT (r.excluded_totals OR COALESCE(main.exclude_from_totals, false)
            OR COALESCE(main_whole.exclude_from_totals, false)) AS in_totals,
       COALESCE(main_whole.id, main.id, r.top_id) AS outing_id,
       r.is_secondary
FROM public.skadia_activity_recordings r
LEFT JOIN public.recording_group_members member ON member.activity_id = r.top_id
LEFT JOIN public.recording_groups grp ON grp.id = member.group_id
LEFT JOIN public.activities main ON main.id = grp.primary_activity_id AND main.user_id IS NOT DISTINCT FROM r.user_id
LEFT JOIN public.activities main_whole ON main_whole.id = main.parent_id AND main_whole.user_id IS NOT DISTINCT FROM r.user_id;

-- An older worker can finish a refresh of the primary without touching its
-- secondaries. Remove their derived rows and invalidate coverage here. Keep
-- stored tracks of permitted secondaries until group counting changes (#181).
WITH stale AS MATERIALIZED (
    SELECT c.user_id, c.activity_id
    FROM public.skadia_activity_contributions c
    JOIN public.skadia_activity_recordings main ON main.activity_id = c.outing_id AND main.user_id = c.user_id
    WHERE c.is_secondary AND main.excluded_heatmap
      AND (EXISTS (SELECT FROM public.heatmap_lines h WHERE h.activity_id = c.activity_id AND h.user_id = c.user_id)
           OR EXISTS (SELECT FROM public.heatmap_points h WHERE h.activity_id = c.activity_id AND h.user_id = c.user_id))
), clear_lines AS (
    DELETE FROM public.heatmap_lines h USING stale s
    WHERE h.activity_id = s.activity_id AND h.user_id = s.user_id
), clear_points AS (
    DELETE FROM public.heatmap_points h USING stale s
    WHERE h.activity_id = s.activity_id AND h.user_id = s.user_id
)
DELETE FROM public.terra_incognita_cache cache USING stale s
WHERE cache.user_id = s.user_id::text;

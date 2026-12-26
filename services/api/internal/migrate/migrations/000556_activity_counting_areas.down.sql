-- Lossy downgrade. Totals determine all five old statistics settings. The
-- old schema can additionally exclude best efforts by category or as a
-- whole. Independent load, segment, place and gear choices are lost.

CREATE OR REPLACE VIEW public.skadia_activity_recordings
WITH (security_invoker = true) AS
SELECT a.id AS activity_id,
       a.user_id,
       COALESCE(parent.id, a.id) AS top_id,
       a.is_group_secondary OR COALESCE(parent.is_group_secondary, false) AS is_secondary,
       a.exclude_from_stats OR COALESCE(parent.exclude_from_stats, false) AS excluded_totals,
       a.exclude_from_stats OR COALESCE(parent.exclude_from_stats, false) AS excluded_load,
       a.exclude_from_stats OR COALESCE(parent.exclude_from_stats, false) AS excluded_records,
       a.exclude_from_stats OR COALESCE(parent.exclude_from_stats, false) AS excluded_segments,
       a.exclude_from_stats OR COALESCE(parent.exclude_from_stats, false) AS excluded_places,
       a.exclude_from_heatmap OR COALESCE(parent.exclude_from_heatmap AND NOT parent.is_virtual, false) AS excluded_heatmap,
       false AS excluded_gear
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
       NOT (r.excluded_places OR COALESCE(main.exclude_from_stats, false)
            OR COALESCE(main_whole.exclude_from_stats, false)) AS in_places,
       NOT (r.excluded_segments OR COALESCE(main.exclude_from_stats, false)
            OR COALESCE(main_whole.exclude_from_stats, false)) AS in_segments,
       COALESCE(main.id, r.activity_id) AS main_activity_id,
       r.top_id,
       NOT (r.excluded_totals OR COALESCE(main.exclude_from_stats, false)
            OR COALESCE(main_whole.exclude_from_stats, false)) AS in_totals,
       COALESCE(main_whole.id, main.id, r.top_id) AS outing_id,
       r.is_secondary
FROM public.skadia_activity_recordings r
LEFT JOIN public.recording_group_members member ON member.activity_id = r.top_id
LEFT JOIN public.recording_groups grp ON grp.id = member.group_id
LEFT JOIN public.activities main ON main.id = grp.primary_activity_id AND main.user_id IS NOT DISTINCT FROM r.user_id
LEFT JOIN public.activities main_whole ON main_whole.id = main.parent_id AND main_whole.user_id IS NOT DISTINCT FROM r.user_id;

DROP TRIGGER counting_from_legacy_records ON public.best_effort_exclusions;
DROP FUNCTION public.counting_from_legacy_records();
INSERT INTO public.best_effort_exclusions (user_id, activity_id, category)
SELECT user_id, id, '__all__' FROM public.activities
WHERE exclude_from_records AND NOT exclude_from_totals;

-- Collapse the flags while both invalidation triggers can still see the
-- changes. The statistics trigger sets the five areas from totals.
ALTER TABLE public.activities DISABLE TRIGGER trg_activities_updated_at;
UPDATE public.activities
SET exclude_from_stats = exclude_from_totals, exclude_from_gear = false
WHERE exclude_from_gear OR exclude_from_stats <> exclude_from_totals
   OR exclude_from_load <> exclude_from_totals OR exclude_from_records <> exclude_from_totals
   OR exclude_from_segments <> exclude_from_totals OR exclude_from_places <> exclude_from_totals;
ALTER TABLE public.activities ENABLE TRIGGER trg_activities_updated_at;

DROP TRIGGER counting_to_legacy_stats ON public.activities;
DROP FUNCTION public.counting_to_legacy_stats();
DROP TRIGGER counting_from_legacy_stats ON public.activities;
DROP FUNCTION public.counting_from_legacy_stats();

CREATE OR REPLACE TRIGGER workshop_update AFTER UPDATE ON public.activities FOR EACH ROW WHEN (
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
) EXECUTE FUNCTION public.workshop_invalidate_row();

CREATE OR REPLACE TRIGGER counting_changes_update AFTER UPDATE ON public.activities FOR EACH ROW WHEN (
    ROW(OLD.exclude_from_stats, OLD.exclude_from_heatmap, OLD.is_group_secondary,
        OLD.parent_id, OLD.started_at, OLD.timezone, OLD.visibility)
    IS DISTINCT FROM
    ROW(NEW.exclude_from_stats, NEW.exclude_from_heatmap, NEW.is_group_secondary,
        NEW.parent_id, NEW.started_at, NEW.timezone, NEW.visibility)
) EXECUTE FUNCTION public.counting_changes_from_activity();

ALTER TABLE public.activities
    DROP COLUMN exclude_from_gear,
    DROP COLUMN exclude_from_places,
    DROP COLUMN exclude_from_segments,
    DROP COLUMN exclude_from_records,
    DROP COLUMN exclude_from_load,
    DROP COLUMN exclude_from_totals;

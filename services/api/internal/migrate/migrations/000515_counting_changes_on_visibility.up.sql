-- Who may see an activity also decides whether its efforts have a rank for
-- everyone and are part of the counts.
CREATE OR REPLACE TRIGGER counting_changes_update AFTER UPDATE ON public.activities FOR EACH ROW WHEN (
    ROW(OLD.exclude_from_stats, OLD.exclude_from_heatmap, OLD.is_group_secondary,
        OLD.parent_id, OLD.started_at, OLD.timezone, OLD.visibility)
    IS DISTINCT FROM
    ROW(NEW.exclude_from_stats, NEW.exclude_from_heatmap, NEW.is_group_secondary,
        NEW.parent_id, NEW.started_at, NEW.timezone, NEW.visibility)
) EXECUTE FUNCTION public.counting_changes_from_activity();

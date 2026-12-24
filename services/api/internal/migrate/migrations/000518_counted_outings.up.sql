-- skadia_counted_activities also tells to which outing a recording belongs and
-- whether it is one of the units an outing consists of. An outing is what the
-- user did as one activity: outing_id is the multisport activity of a leg, or
-- else the recording itself, and is_whole marks the row that stands for it.
-- is_unit marks the rows to add up: a leg, or a whole without legs. A
-- multisport activity with legs is no unit, since its legs carry its values.
-- Sources an old merge hid under its result through parent_id are no legs.
--
-- The privileges stay as they are: replacing a view keeps them, and new columns
-- are part of a grant on the whole view.
CREATE OR REPLACE VIEW public.skadia_counted_activities
WITH (security_invoker = true) AS
SELECT r.activity_id,
       r.user_id,
       NOT r.excluded_totals AS in_totals,
       NOT r.excluded_load AS in_load,
       NOT r.excluded_records AS in_records,
       NOT r.excluded_segments AS in_segments,
       NOT r.excluded_places AS in_places,
       NOT r.excluded_heatmap AS in_heatmap,
       NOT r.excluded_gear AS in_gear,
       r.top_id AS outing_id,
       r.top_id = r.activity_id AS is_whole,
       r.top_id <> r.activity_id OR NOT EXISTS (
           SELECT 1 FROM public.activities leg
           WHERE leg.parent_id = r.activity_id AND leg.user_id IS NOT DISTINCT FROM r.user_id
             AND NOT EXISTS (
                 SELECT 1 FROM public.activity_fusion_memberships fm
                 WHERE fm.source_id = leg.id AND fm.merged_id = leg.parent_id
                   AND fm.user_id IS NOT DISTINCT FROM leg.user_id
             )
       ) AS is_unit
FROM public.skadia_activity_recordings r
WHERE NOT r.is_secondary;

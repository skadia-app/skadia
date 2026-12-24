-- Segment ranks, records and counts follow the counting rule. in_segments of
-- skadia_activity_contributions is false if the recording, its multisport
-- activity or the primary of its group is left out. main_activity_id is the
-- primary of the group, or the recording itself: recordings that share it
-- cover the same ride, and a traversal several of them have counts once. top_id
-- is the multisport activity of a leg, or else the recording itself. In a group,
-- the primary and its legs have top_id = main_activity_id, unless the primary is
-- itself a leg, as in groups from before such parts were kept out of them. A leg
-- in no group has itself as main_activity_id.
--
-- The view no longer compares the account of the group, a column the read-only
-- role may not read. The account of the primary is still compared.
CREATE OR REPLACE VIEW public.skadia_activity_contributions
WITH (security_invoker = true) AS
SELECT r.activity_id,
       r.user_id,
       NOT (r.excluded_places OR COALESCE(main.exclude_from_stats, false)
            OR COALESCE(main_whole.exclude_from_stats, false)) AS in_places,
       NOT (r.excluded_segments OR COALESCE(main.exclude_from_stats, false)
            OR COALESCE(main_whole.exclude_from_stats, false)) AS in_segments,
       COALESCE(main.id, r.activity_id) AS main_activity_id,
       r.top_id
FROM public.skadia_activity_recordings r
LEFT JOIN public.recording_group_members member ON member.activity_id = r.top_id
LEFT JOIN public.recording_groups grp ON grp.id = member.group_id
LEFT JOIN public.activities main ON main.id = grp.primary_activity_id AND main.user_id IS NOT DISTINCT FROM r.user_id
LEFT JOIN public.activities main_whole ON main_whole.id = main.parent_id AND main_whole.user_id IS NOT DISTINCT FROM r.user_id;

-- The assistant and previews of rules read the view with the read-only role,
-- which sees the groups of its account for that.
DO $grants$
DECLARE
    reader name := public.skadia_db_role('skadia_readonly');
BEGIN
    EXECUTE pg_catalog.format('GRANT SELECT ON TABLE public.skadia_activity_contributions TO %I', reader);
    EXECUTE pg_catalog.format('GRANT SELECT (id, primary_activity_id) ON TABLE public.recording_groups TO %I', reader);
    EXECUTE pg_catalog.format($policy$
        CREATE POLICY user_isolation_direct ON public.recording_groups FOR SELECT TO %I
        USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)
    $policy$, reader);
END
$grants$;

-- Tags describe a whole outing, but any of its recordings may carry them: a leg,
-- or the second device of a recording group. Three new columns of
-- skadia_activity_contributions lead from each recording to its outing.
-- in_totals is in_places for sums and counters. outing_id is the activity that
-- stands for the outing: the primary of the group, or its multisport activity,
-- or else the own multisport activity or the recording itself. It differs from
-- main_activity_id for a leg in no group. is_secondary is that of
-- skadia_activity_recordings.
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

-- skadia_outing_contributions also says whether the outing counts, which is the
-- same for all its recordings. It does if one of its units counts: a leg, or the
-- activity itself if it has no legs. If the activity is not visible, such as a
-- source of a merge whose result left the group, the outing does not count.
-- These are the outings with a unit that counts in skadia_counted_activities.
--
-- is_secondary belongs into the condition and not into the FILTER: an activity
-- whose legs are all secondaries, as in old groups, still has legs.
--
-- The window reads all recordings of an account, so this is a view of its own:
-- segments look up single activities in the other one.
CREATE VIEW public.skadia_outing_contributions
WITH (security_invoker = true) AS
SELECT c.activity_id,
       c.user_id,
       c.top_id,
       c.outing_id,
       c.in_totals,
       c.in_places,
       COALESCE(bool_or(c.in_totals AND NOT c.is_secondary) FILTER (WHERE c.top_id = c.outing_id AND c.activity_id <> c.outing_id) OVER outing,
                bool_or(c.in_totals AND NOT c.is_secondary) FILTER (WHERE c.activity_id = c.outing_id) OVER outing,
                false) AS outing_totals,
       COALESCE(bool_or(c.in_places AND NOT c.is_secondary) FILTER (WHERE c.top_id = c.outing_id AND c.activity_id <> c.outing_id) OVER outing,
                bool_or(c.in_places AND NOT c.is_secondary) FILTER (WHERE c.activity_id = c.outing_id) OVER outing,
                false) AS outing_places
FROM public.skadia_activity_contributions c
WINDOW outing AS (PARTITION BY c.user_id, c.outing_id);

DO $grants$
DECLARE
    grantee record;
    reader name;
BEGIN
    -- Remove grants copied from the defaults of an installation.
    REVOKE ALL ON TABLE public.skadia_outing_contributions FROM PUBLIC;
    FOR grantee IN
        SELECT DISTINCT r.rolname
        FROM pg_catalog.pg_class AS c
        CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS acl
        JOIN pg_catalog.pg_roles AS r ON r.oid = acl.grantee
        WHERE c.oid = 'public.skadia_outing_contributions'::regclass AND acl.grantee <> c.relowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON TABLE public.skadia_outing_contributions FROM %I CASCADE', grantee.rolname);
    END LOOP;
    FOREACH reader IN ARRAY ARRAY[public.skadia_db_role('skadia_readonly'), public.skadia_db_role('skadia_request')]
    LOOP
        EXECUTE pg_catalog.format(
            'GRANT SELECT ON TABLE public.skadia_activity_contributions, public.skadia_outing_contributions TO %I', reader);
    END LOOP;
END
$grants$;

-- The views join these tables as well. Without statistics about an account the
-- planner expects a single row and may read all of them for each activity, most
-- of all in the restricted roles. By default a tenth of all rows has to change
-- first, so on a large installation the merges and groups of a new account
-- stayed unknown for a long time. The threshold keeps its default of 50 rows:
-- a small table must not be analyzed later than before.
ALTER TABLE public.activity_fusion_memberships SET (autovacuum_analyze_scale_factor = 0.002);
ALTER TABLE public.recording_groups SET (autovacuum_analyze_scale_factor = 0.002);
ALTER TABLE public.recording_group_members SET (autovacuum_analyze_scale_factor = 0.002);

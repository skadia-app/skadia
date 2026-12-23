-- A fusion inside a recording group keeps its sources as members next to the
-- result. The activity list hides a source, so a group whose primary is a
-- source disappears from it. The automatic primary rule therefore no longer
-- chooses a source while the group has another member. A result stands for the
-- recordings and the choices the user merged, so it comes before a single
-- recording that joins later, even if that is somewhat longer. A result that
-- covers only a part of the trip has no such advantage.
--
-- The rule, still the single implementation for every automatic choice:
--   1. Results of a fusion come first, then recordings that were not merged,
--      then sources whose result is not among the given activities, then
--      sources whose result is. Only the first of these four that has members
--      takes part in the steps below.
--      A result counts as a recording that was not merged when its span (2.) is
--      less than half of the longest one among the results and recordings that
--      were not merged. The recording of the whole trip is then the primary.
--      The result of a fusion that was merged again is a source itself. A leg of
--      a multisport activity follows that activity, as in
--      skadia_activity_recordings.
--   2. Covered time = ended_at - started_at (wall-clock span of the recording,
--      pauses included).
--   3. A member is eligible when its span is at least
--      max_span - max(10 % of max_span, 120 s). A member without a span is not
--      eligible, unless no member has one; then every member is eligible.
--   4. Among the eligible members: most field richness, then the longer span,
--      then the older row (created_at), then the id.
--
-- Existing groups keep their primary. The rule applies the next time it
-- chooses.
CREATE OR REPLACE FUNCTION public.fn_recording_group_pick_primary(p_activity_ids UUID[])
RETURNS UUID
LANGUAGE sql STABLE
SET search_path = pg_catalog, public
AS $$
    WITH activity AS (
        SELECT a.id,
               a.created_at,
               CASE WHEN a.started_at IS NOT NULL AND a.ended_at >= a.started_at
                    THEN EXTRACT(EPOCH FROM a.ended_at - a.started_at)
               END AS span_s,
               public.fn_recording_group_field_richness(
                   a.avg_heart_rate, a.avg_power_w, a.has_gps,
                   a.avg_temperature_c, a.avg_cadence, a.elevation_gain_m
               ) AS richness,
               COALESCE((
                   SELECT MAX(CASE WHEN fm.merged_id = ANY(p_activity_ids) THEN 2 ELSE 1 END)
                     FROM public.activity_fusion_memberships fm
                    WHERE fm.source_id IN (a.id, a.parent_id)
                      AND fm.user_id = a.user_id
               ), CASE WHEN EXISTS (
                   SELECT 1
                     FROM public.activity_fusion_memberships fm
                    WHERE fm.merged_id = a.id
                      AND fm.user_id = a.user_id
               ) THEN -1 ELSE 0 END) AS tier
          FROM public.activities a
         WHERE a.id = ANY(p_activity_ids)
    ), ranked AS (
        SELECT id, created_at, span_s, richness,
               CASE WHEN tier = -1 AND span_s < 0.5 * MAX(span_s) FILTER (WHERE tier <= 0) OVER ()
                    THEN 0 ELSE tier
               END AS tier
          FROM activity
    ), members AS (
        SELECT * FROM ranked WHERE tier = (SELECT MIN(tier) FROM ranked)
    ), bound AS (
        SELECT MAX(span_s) AS max_span FROM members
    )
    SELECT m.id
      FROM members m
     CROSS JOIN bound b
     WHERE b.max_span IS NULL
        OR m.span_s >= b.max_span - GREATEST(0.10 * b.max_span, 120)
     ORDER BY m.richness DESC, m.span_s DESC NULLS LAST, m.created_at ASC, m.id ASC
     LIMIT 1
$$;

-- The owner's map lines now follow the full track, also inside privacy zones.
-- This renews the lines of all activities of all accounts:
--   * An activity with lines, also a secondary recording of a group, gets the
--     lines of its full track.
--   * An activity that the heatmap draws but that has no lines, for example
--     because it lies entirely in a zone, gets some.
--   * Any other activity without lines stays without, and the lines of an
--     activity without a stored track stay as they are.
-- Zones do not select the activities: once the last zone is deleted, nothing
-- shows any more that lines are still clipped.
--
-- The locks follow the order in which activities and accounts are deleted:
-- activities by id, accounts, lines. Reading the lines stays possible. An older
-- version that writes an activity at the same time waits for the lines and then
-- replaces what this migration stored.
SET LOCAL lock_timeout = '3s';

-- Only these activities are changed. One stored after this statement would
-- otherwise be locked out of order.
CREATE TEMP TABLE _own_map_activities ON COMMIT DROP AS
SELECT a.id, a.user_id
FROM public.activities a
WHERE EXISTS (SELECT FROM public.activity_tracks t WHERE t.activity_id = a.id AND t.track_full IS NOT NULL)
ORDER BY a.id
FOR KEY SHARE OF a;

SELECT FROM public.users
WHERE id IN (SELECT user_id FROM _own_map_activities)
ORDER BY id
FOR KEY SHARE;

LOCK TABLE public.heatmap_lines IN SHARE ROW EXCLUSIVE MODE;

-- Lines that already fit are not written again.
CREATE TEMP TABLE _own_map_changed ON COMMIT DROP AS
SELECT a.id
FROM _own_map_activities locked
JOIN public.activities a ON a.id = locked.id
JOIN public.activity_tracks t ON t.activity_id = a.id AND t.track_full IS NOT NULL
CROSS JOIN LATERAL (
    SELECT array_agg(h.geom ORDER BY h.id) AS lines
    FROM public.heatmap_lines h WHERE h.activity_id = a.id
) stored
CROSS JOIN LATERAL (
    SELECT array_agg(l.geom ORDER BY l.n) AS lines
    FROM public.skadia_heatmap_track_lines(t.track_full) WITH ORDINALITY l(geom, n)
) wanted
WHERE wanted.lines IS DISTINCT FROM stored.lines
  AND (stored.lines IS NOT NULL OR (a.has_gps AND NOT a.is_virtual AND EXISTS (
      SELECT FROM public.skadia_counted_activities counted
      WHERE counted.activity_id = a.id AND counted.user_id = a.user_id AND counted.in_heatmap
  )));

DELETE FROM public.heatmap_lines h USING _own_map_changed c WHERE h.activity_id = c.id;

INSERT INTO public.heatmap_lines (user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
SELECT a.user_id, a.id, a.sport_type, a.sub_type, l.geom, ST_Transform(l.geom, 3857), a.started_at::date
FROM _own_map_changed c
JOIN public.activities a ON a.id = c.id
JOIN public.activity_tracks t ON t.activity_id = a.id
CROSS JOIN LATERAL public.skadia_heatmap_track_lines(t.track_full) WITH ORDINALITY l(geom, n)
ORDER BY a.id, l.n;

-- The explored area is computed again from the new lines on demand.
DELETE FROM public.terra_incognita_cache;

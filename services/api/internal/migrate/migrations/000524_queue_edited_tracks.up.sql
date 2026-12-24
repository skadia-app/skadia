-- The track of a trimmed or split activity now holds only the part of the
-- recording it shows. Queue all of them, so that the background job cuts the
-- stored tracks and rebuilds the heatmap, places, surfaces and lifts from them.
INSERT INTO activity_derived_recompute_queue AS q (activity_id, user_id, bulk, requested_at, rebuild_track_at)
SELECT a.id, a.user_id, true, clock_timestamp(), clock_timestamp()
  FROM activities a
 WHERE EXISTS (SELECT 1 FROM activity_edits e WHERE e.activity_id = a.id AND e.edit_type IN ('trim', 'split'))
 ORDER BY a.user_id, a.started_at DESC, a.id
ON CONFLICT (activity_id) DO UPDATE
   SET requested_at = clock_timestamp(),
       rebuild_track_at = clock_timestamp(),
       attempts = 0,
       last_error = NULL,
       recompute_derived = true;

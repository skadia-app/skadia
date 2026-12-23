-- Average, maximum and normalized power of a trimmed or split activity now
-- follow the points it keeps. Queue the ones with power, so that the background
-- job recalculates them from the stored streams.
INSERT INTO activity_derived_recompute_queue AS q (activity_id, user_id, bulk, requested_at)
SELECT a.id, a.user_id, true, clock_timestamp()
  FROM activities a
 WHERE a.avg_power_w IS NOT NULL
   AND EXISTS (SELECT 1 FROM activity_edits e WHERE e.activity_id = a.id AND e.edit_type IN ('trim', 'split'))
 ORDER BY a.user_id, a.started_at DESC, a.id
ON CONFLICT (activity_id) DO UPDATE
   SET requested_at = clock_timestamp(),
       attempts = 0,
       last_error = NULL,
       recompute_derived = true;

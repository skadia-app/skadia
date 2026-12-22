-- Stored values were also calculated for short and uneven efforts, where they
-- say nothing about endurance. Clear them and queue the activities: the
-- background job stores a value again if the effort was steady.
INSERT INTO activity_derived_recompute_queue AS q (activity_id, user_id, bulk, requested_at)
SELECT a.id, a.user_id, true, clock_timestamp()
  FROM activities a
 WHERE a.aerobic_decoupling IS NOT NULL
 ORDER BY a.user_id, a.started_at DESC, a.id
ON CONFLICT (activity_id) DO UPDATE
   SET requested_at = clock_timestamp(),
       attempts = 0,
       last_error = NULL,
       recompute_derived = true;

UPDATE activities SET aerobic_decoupling = NULL WHERE aerobic_decoupling IS NOT NULL;

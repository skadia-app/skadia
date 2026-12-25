-- Intervals and climbs are now also detected without GPS, and results that need
-- positions no longer keep automation rules waiting there. Queue the activities
-- without GPS, so that the background job recalculates them from the stored
-- streams. It does not run rules.
INSERT INTO activity_derived_recompute_queue AS q (activity_id, user_id, bulk, requested_at)
SELECT a.id, a.user_id, true, clock_timestamp()
  FROM activities a
 WHERE NOT a.has_gps
 ORDER BY a.user_id, a.started_at DESC, a.id
ON CONFLICT (activity_id) DO UPDATE
   SET requested_at = clock_timestamp(),
       attempts = 0,
       retry_at = NULL,
       last_error = NULL,
       recompute_derived = true;

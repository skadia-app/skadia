-- Power records and normalized power are calculated differently now: records
-- cover the exact duration, and freewheeling and pauses follow one rule.
-- Queue every activity with power, or with a stored power record, so that the
-- background job recalculates its derived results from the stored streams. The
-- job works in the order of the requests: activities close in time share the
-- recalculation of the training load, and the latest come first.
INSERT INTO activity_derived_recompute_queue AS q (activity_id, user_id, bulk, requested_at)
SELECT a.id, a.user_id, true, clock_timestamp()
  FROM activities a
 WHERE a.avg_power_w > 0
    OR a.max_power_w > 0
    OR a.normalized_power_w > 0
    OR a.computed_np_w IS NOT NULL
    OR EXISTS (SELECT 1 FROM best_efforts b WHERE b.activity_id = a.id AND b.category LIKE 'power\_%')
 ORDER BY a.user_id, a.started_at DESC, a.id
ON CONFLICT (activity_id) DO UPDATE
   SET requested_at = clock_timestamp(),
       attempts = 0,
       last_error = NULL,
       recompute_derived = true;

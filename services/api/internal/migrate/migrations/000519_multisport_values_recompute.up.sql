-- The statistics take the times and the calendar day of a multisport activity
-- from its own row. Rows of older versions can lack them and the time zone.
-- They are queued if a leg has what they lack: the recompute takes it over.
INSERT INTO activity_derived_recompute_queue AS q (activity_id, user_id, bulk, requested_at)
SELECT a.id, a.user_id, true, clock_timestamp()
  FROM activities a
 WHERE EXISTS (
         SELECT 1
           FROM activities leg
          WHERE leg.parent_id = a.id
            AND leg.user_id = a.user_id
            AND ((COALESCE(a.timezone, '') = '' AND leg.timezone <> '')
                 OR (a.distance_m IS NULL AND leg.distance_m IS NOT NULL)
                 OR (a.elapsed_time_s IS NULL AND leg.elapsed_time_s IS NOT NULL)
                 OR (a.timer_time_s IS NULL AND leg.timer_time_s IS NOT NULL)
                 OR (a.moving_time_s IS NULL AND leg.moving_time_s IS NOT NULL))
            AND NOT EXISTS (
                SELECT 1
                  FROM activity_fusion_memberships m
                 WHERE m.merged_id = a.id
                   AND m.source_id = leg.id))
 ORDER BY a.user_id, a.started_at DESC, a.id
ON CONFLICT (activity_id) DO UPDATE
   SET requested_at = clock_timestamp(),
       attempts = 0,
       last_error = NULL,
       recompute_derived = true;

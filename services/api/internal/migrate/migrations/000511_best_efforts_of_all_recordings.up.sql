-- Best efforts are now stored for every recording, also for one that is left
-- out of the records, for a secondary of a recording group and for the source
-- of a fused activity: skadia_counted_activities decides at read time which of
-- them count. Recordings that had none for that reason are queued, so that they
-- are complete as soon as they count again.
INSERT INTO activity_derived_recompute_queue AS q (activity_id, user_id, bulk, requested_at)
SELECT a.id, a.user_id, true, clock_timestamp()
  FROM activities a
 WHERE (a.exclude_from_stats
        OR a.is_group_secondary
        OR EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.source_id = a.id))
   AND (a.num_sessions IS NULL OR a.num_sessions <= 1)
   AND NOT EXISTS (SELECT 1 FROM best_efforts be WHERE be.activity_id = a.id)
 ORDER BY a.user_id, a.started_at DESC, a.id
ON CONFLICT (activity_id) DO UPDATE
   SET requested_at = clock_timestamp(),
       attempts = 0,
       last_error = NULL,
       recompute_derived = true;

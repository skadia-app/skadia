-- A merged activity now gets its track, places, surfaces, lifts, detected laps
-- and training load from its own recording, in the background job. Queue the
-- existing ones for it. One without stored positions keeps its track, which could
-- not be built again; one without GPS was queued by 000536.
INSERT INTO activity_derived_recompute_queue AS q (activity_id, user_id, bulk, requested_at, rebuild_track_at)
SELECT a.id, a.user_id, true, clock_timestamp(), clock_timestamp()
  FROM activities a
 WHERE a.has_gps
   AND EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.merged_id = a.id)
   AND EXISTS (SELECT 1 FROM activity_streams s WHERE s.activity_id = a.id AND s.lat IS NOT NULL AND s.lng IS NOT NULL)
 ORDER BY a.user_id, a.started_at DESC, a.id
ON CONFLICT (activity_id) DO UPDATE
   SET requested_at = clock_timestamp(),
       rebuild_track_at = clock_timestamp(),
       attempts = 0,
       retry_at = NULL,
       last_error = NULL,
       recompute_derived = true;

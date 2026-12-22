-- The power of a foot pod or another additional sensor now applies everywhere,
-- not only to the training load. Queue the activities that can have one, so that
-- the background job recalculates their results from the stored streams. The
-- list of apps does not know every sensor: all FIT recordings on foot are
-- queued, but only if any recording of this installation defined such a field.
-- Old rows can lack the format.
INSERT INTO activity_derived_recompute_queue AS q (activity_id, user_id, bulk, requested_at)
SELECT a.id, a.user_id, true, clock_timestamp()
  FROM activities a
 WHERE COALESCE(a.original_file_format, 'fit') = 'fit'
   AND EXISTS (SELECT 1 FROM developer_field_definitions f WHERE f.field_name = 'Power')
   AND (a.sport_type IN ('running', 'walking', 'hiking', 'mountaineering', 'snowshoeing',
                         'floor_climbing', 'geocaching')
        OR EXISTS (SELECT 1
                     FROM activity_developer_apps p
                     JOIN developer_field_definitions f ON f.application_id = p.application_id
                    WHERE p.activity_id = a.id AND f.field_name = 'Power'))
 ORDER BY a.user_id, a.started_at DESC, a.id
ON CONFLICT (activity_id) DO UPDATE
   SET requested_at = clock_timestamp(),
       attempts = 0,
       last_error = NULL,
       recompute_derived = true;

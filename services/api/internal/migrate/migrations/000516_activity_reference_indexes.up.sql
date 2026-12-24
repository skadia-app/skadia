-- Deleting an activity looks for rows that name it in every table with a
-- reference to activities. Without an index on that column each lookup reads the
-- whole table, for every deleted activity.
CREATE INDEX idx_import_log_activity ON import_log (activity_id) WHERE activity_id IS NOT NULL;
CREATE INDEX idx_segments_source_activity ON segments (source_activity_id) WHERE source_activity_id IS NOT NULL;
CREATE INDEX idx_recording_groups_primary_activity ON recording_groups (primary_activity_id) WHERE primary_activity_id IS NOT NULL;
CREATE INDEX idx_fusion_candidates_activity_a ON fusion_candidates (activity_id_a);
CREATE INDEX idx_fusion_candidates_activity_b ON fusion_candidates (activity_id_b);
CREATE INDEX idx_best_effort_exclusions_activity ON best_effort_exclusions (activity_id);
CREATE INDEX idx_segment_recalc_run_activities_activity ON segment_recalculation_run_activities (activity_id);

-- These two left out replaced observations and deleted content, which the lookup
-- has to find too.
DROP INDEX idx_target_activity_observations_activity;
CREATE INDEX idx_target_activity_observations_activity
    ON target_activity_observations (activity_id, occurred_at DESC) WHERE activity_id IS NOT NULL;
DROP INDEX idx_target_user_content_activity;
CREATE INDEX idx_target_user_content_activity
    ON target_user_content (activity_id, created_at DESC) WHERE activity_id IS NOT NULL;

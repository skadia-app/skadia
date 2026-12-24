DROP INDEX idx_target_user_content_activity;
CREATE INDEX idx_target_user_content_activity
    ON target_user_content (activity_id, created_at DESC)
    WHERE activity_id IS NOT NULL AND deleted_at IS NULL;
DROP INDEX idx_target_activity_observations_activity;
CREATE INDEX idx_target_activity_observations_activity
    ON target_activity_observations (activity_id, occurred_at DESC)
    WHERE activity_id IS NOT NULL AND superseded_at IS NULL;

DROP INDEX idx_segment_recalc_run_activities_activity;
DROP INDEX idx_best_effort_exclusions_activity;
DROP INDEX idx_fusion_candidates_activity_b;
DROP INDEX idx_fusion_candidates_activity_a;
DROP INDEX idx_recording_groups_primary_activity;
DROP INDEX idx_segments_source_activity;
DROP INDEX idx_import_log_activity;

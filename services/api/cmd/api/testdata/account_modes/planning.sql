-- The visit of a place, which the server only notes from its own matching.
INSERT INTO target_activity_observations (overlay_subject_kind, subject_id, activity_id, user_id, observation_type, source_type, source_id, source_occurrence_key, occurred_at)
VALUES ('place', '$place$', '$act$', '$a$', 'visit', 'manual', 'synthetic', 'synthetic', '2026-11-03T08:00:00Z');

-- Imports from other services, whose files the plan cannot fetch.
INSERT INTO import_log (user_id, source_platform, filename, status, activity_id, duration_ms) VALUES ('$a$', 'synthetic', 'synthetic-import.fit', 'completed', '$act$', 12);
INSERT INTO import_queue (user_id, queue_type, original_filename, content_type, metadata, created_at)
VALUES ('$a$', 'sport_conflict', '', '', '{"activity_id": "$act$", "file_sport": "cycling", "file_source": "synthetic", "platform_sport": "cycling", "platform_source": "synthetic"}', '2026-11-20T08:00:00Z');
INSERT INTO import_ignored_photos (user_id, file_hash) VALUES ('$a$', 'synthetic');
INSERT INTO deleted_recordings (user_id, file_hash) VALUES ('$a$', 'synthetic');
WITH garmin AS (
	INSERT INTO garmin_import_jobs (user_id, status, source_path, total_modules, completed_modules)
	VALUES ('$a$', 'completed', 'synthetic-garmin', 7, 7) RETURNING id
), strava AS (
	INSERT INTO strava_import_jobs (user_id, status, source_path, total_modules, completed_modules)
	VALUES ('$a$', 'completed', 'synthetic-strava', 5, 5) RETURNING id
), komoot AS (
	INSERT INTO background_jobs (user_id, job_type, entity_name, status, progress_current, progress_total, finished_at)
	VALUES ('$a$', 'komoot_import', 'synthetic komoot', 'completed', 3, 3, now()) RETURNING id
)
SELECT 'garmin', id FROM garmin UNION ALL SELECT 'strava', id FROM strava UNION ALL SELECT 'komoot', id FROM komoot;

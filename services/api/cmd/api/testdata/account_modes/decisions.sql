-- A value that waits for a decision, one that could not be changed, a question
-- about the sport and a part with a grade.
INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, review_state, file_value, applied_value)
VALUES ('$ride$', '$a$', 'distance', 'gps', 'auto', 'open', 5948, 5948)
ON CONFLICT (activity_id, metric) DO UPDATE SET source = 'gps', origin = 'auto', review_state = 'open', file_value = 5948, applied_value = 5948;
INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, review_state, file_value, applied_value)
VALUES ('$ride$', '$a$', 'elevation', 'file', 'auto', 'open', 240, 240)
ON CONFLICT (activity_id, metric) DO UPDATE SET review_state = 'open';
INSERT INTO activity_value_transitions (activity_id, user_id, metric, target_source, failed_code) VALUES ('$ride$', '$a$', 'elevation', 'dem', 'synthetic');
INSERT INTO import_queue (user_id, queue_type, original_filename, content_type, metadata)
VALUES ('$a$', 'sport_conflict', '', '', '{"activity_id": "$ride$", "api_sport": "running", "fit_sport": "cycling"}');
UPDATE activities SET sport_conflict_pending = true WHERE id = '$ride$';
INSERT INTO activity_splits (activity_id, message_index, split_type) VALUES ('$ride$', 0, 'synthetic_split');
SELECT 'split', id FROM activity_splits WHERE activity_id = '$ride$';

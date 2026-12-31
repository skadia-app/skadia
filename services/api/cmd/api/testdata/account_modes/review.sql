-- The check of a value that found something in one part of an activity.
INSERT INTO activity_value_decisions (activity_id, user_id, metric, review_state) VALUES ('$run$', '$a$', 'distance', 'open')
ON CONFLICT (activity_id, metric) DO UPDATE SET review_state = 'open';
SELECT 'open', '$run$';

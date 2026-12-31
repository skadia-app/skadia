-- The check of a value found something in the recordings of both accounts.
INSERT INTO activity_value_decisions (activity_id, user_id, metric, review_state) VALUES ('$act$', '$a$', 'distance', 'open'), ('$his$', '$b$', 'distance', 'open')
ON CONFLICT (activity_id, metric) DO UPDATE SET review_state = 'open', source = NULL;
SELECT 'values', 'open';

-- An area that is to be removed.
UPDATE geo_areas SET requested_ops = '{delete}', desired_rev = desired_rev + 1, manual_requested_at = now(), next_attempt_at = NULL;
SELECT 'remove', 'requested';

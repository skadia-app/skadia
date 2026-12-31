-- An area that is kept up to date.
UPDATE geo_areas SET auto_update = true, osm_generation = 1, desired_rev = 1, applied_rev = 1, requested_ops = '{}', refresh_requested_at = NULL, next_attempt_at = NULL WHERE id = '$area$';
SELECT 'refresh', 'possible';

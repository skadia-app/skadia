-- The routing data of the area comes from an older version.
UPDATE geo_areas SET features = '{osm_data,coverage}', desired_rev = 1, applied_rev = 1, requested_ops = '{}', refresh_requested_at = NULL WHERE id = '$area$';
INSERT INTO geo_artifacts (kind, cell, state, origin, input_version) VALUES ('coverage_tile', '1_1', 'present', 'build', 'synthetic')
ON CONFLICT (kind, cell) DO UPDATE SET input_version = 'synthetic', state = 'present', cleanup_requested_at = NULL;
SELECT 'rebuild', 'needed';

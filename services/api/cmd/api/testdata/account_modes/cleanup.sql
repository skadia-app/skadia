-- Two requests to delete files that no run has carried out yet.
INSERT INTO geo_artifacts (kind, cell, state, origin, cleanup_requested_at) VALUES ('coverage_tile', '1_1', 'present', 'build', now())
ON CONFLICT (kind, cell) DO UPDATE SET cleanup_requested_at = now();
INSERT INTO server_settings (key, value) VALUES ('geodata.cleanup_intermediate.filtered', '{"requested_at":"2026-11-03T08:00:00Z","count":1,"bytes":9,"files":["synthetic-filtered.osm.pbf"]}')
ON CONFLICT (key) DO UPDATE SET value = excluded.value;
SELECT 'cleanup', 'requested';

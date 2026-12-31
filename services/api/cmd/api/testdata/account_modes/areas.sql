-- An area of the map data as its import leaves it, without the import, and a
-- recording of the administrator outside of it.
INSERT INTO geo_areas (id, kind, label, min_lon, min_lat, max_lon, max_lat, features, applied_rev, osm_generation, enriched_generation)
VALUES ('area-00000001', 'bbox', 'Synthetic area', 1, 1, 1.1, 1.1, '{osm_data}', 1, 1, 1);
INSERT INTO geo_artifacts (kind, cell, state, origin, input_version) VALUES ('routing_landmarks', 'global', 'present', 'build', 'synthetic');
INSERT INTO osm_import_regions (region_id, label, continent, imported_at) VALUES ('synthetic', 'Synthetic region', 'europe', '2026-11-03 08:00+00');
INSERT INTO activities (user_id, sport_type, started_at, start_location)
VALUES ('$admin$', 'cycling', '2026-11-03 08:00+00', ST_SetSRID(ST_MakePoint(133.5, -25.5), 4326));
SELECT 'area', 'area-00000001';

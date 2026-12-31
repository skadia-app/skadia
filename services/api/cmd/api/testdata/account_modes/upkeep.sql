-- What the server derived from the recordings is gone, two of them hold their
-- first seconds twice, and all name an application that the server knows.
DELETE FROM heatmap_lines;
DELETE FROM heatmap_points;
DELETE FROM activity_weather;
DELETE FROM activity_enrichments;
DELETE FROM best_efforts;
UPDATE user_files SET status = 'archived' WHERE file_type IN ('thumb', 'preview');
UPDATE activities SET timezone = NULL, sunrise_at = NULL, sunset_at = NULL, max_heart_rate = 171, avg_heart_rate = 141, visited_country_codes = '{XA}';
-- An imported picture names its photo.
UPDATE user_files f SET parent_type = 'photo', parent_id = p.id FROM activity_photos p WHERE p.file_id = f.id;
UPDATE activity_photos SET phash = NULL, width = NULL, clip_embedding_error = 'embedding_failed', clip_embedding_error_file_id = file_id, clip_embedding_error_file_updated_at = now();
-- A mask hides every size that is not negative.
UPDATE user_files SET has_sidecar = false, size_bytes = -1 WHERE file_type = 'activity';
INSERT INTO developer_field_definitions (application_id, developer_data_index, field_definition_number, field_name)
VALUES (decode('2752dcf8d7c611eda31f1b4b4540e742', 'hex'), 0, 0, 'recovery_time');
UPDATE activity_streams SET developer_fields = '{"recovery_time": 17}';
INSERT INTO activity_streams SELECT * FROM activity_streams WHERE activity_id IN ('$act$', '$his$') ORDER BY time LIMIT 20;
INSERT INTO osm_way_regions (osm_id, region_id) VALUES (1, 'synthetic');
-- A cycle route leads over the way, which does not know it yet.
INSERT INTO osm_routes (osm_id, route, network, source_region, geom) SELECT 1, 'bicycle', 'lcn', 'synthetic', ST_Multi(geom) FROM osm_ways WHERE osm_id = 1;
INSERT INTO osm_route_members (route_osm_id, way_osm_id, source_region) VALUES (1, 1, 'synthetic');
-- No run of the server is to pick up what these changes have noted.
DELETE FROM counting_changes;
SELECT 'upkeep', 'needed';

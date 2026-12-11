-- Reverts the geodata cell consistency schema.

-- The schedule columns come back with their original defaults; their values
-- are not restored.
ALTER TABLE osm_import_regions
    ADD COLUMN IF NOT EXISTS update_interval TEXT DEFAULT 'manual',
    ADD COLUMN IF NOT EXISTS update_weekday INT DEFAULT 1,
    ADD COLUMN IF NOT EXISTS update_day INT DEFAULT 1,
    ADD COLUMN IF NOT EXISTS update_hour INT DEFAULT 3;

-- A waiting rebuild of outdated cells is dropped; the area keeps its other ops.
UPDATE geo_areas
   SET requested_ops = array_remove(requested_ops, 'rebuild_outdated'),
       updated_at = now()
 WHERE 'rebuild_outdated' = ANY (requested_ops);
ALTER TABLE geo_areas DROP CONSTRAINT geo_areas_requested_ops_check;
ALTER TABLE geo_areas ADD CONSTRAINT geo_areas_requested_ops_check
    CHECK (requested_ops <@ ARRAY['reimport', 'rebuild', 'redownload', 'redownload_if_too_old', 'delete', 'remove_osm']::text[]);

ALTER TABLE geo_artifacts DROP COLUMN IF EXISTS cleanup_requested_at;

-- Waiting requests to delete intermediate files go with the cell requests.
DELETE FROM server_settings WHERE starts_with(key, 'geodata.cleanup_intermediate.');

-- The segment build capability per geodata worker and the planned area
-- changes (one-time schedules of geodata.change_area) are unknown before.
-- Runs of the planned changes keep their history; their schedule link is
-- cleared by the foreign key.
DELETE FROM server_settings WHERE key = 'geodata.segment_build_available';
DELETE FROM task_schedules WHERE task_key = 'geodata.change_area';

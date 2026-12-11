-- Reverts the geodata area schema and gives the OSM update schedules back.

-- The geodata tasks do not exist before this migration.
DELETE FROM task_schedules WHERE task_key IN ('geodata.refresh', 'geodata.reconcile');

UPDATE task_schedules
   SET retired = false,
       updated_at = now()
 WHERE task_key = 'geodata.osm_update';

-- Markers that describe the dropped tables; a later up must adopt again.
DELETE FROM server_settings WHERE key IN ('geodata.adopted', 'geodata.version');

DROP TABLE IF EXISTS geo_artifacts;
DROP TABLE IF EXISTS geo_sources;
DROP TABLE IF EXISTS geo_areas;

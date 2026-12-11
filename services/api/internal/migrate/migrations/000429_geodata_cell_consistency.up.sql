-- Geodata cell consistency: cells can be marked for deletion, areas can ask
-- for a rebuild of their outdated cells only, and the per-region schedule
-- columns of the retired OSM update go away.

-- Set by POST /admin/geodata/cleanup; the reconcile run deletes the cell's
-- files and row, or clears the flag when an area desires the cell again.
ALTER TABLE geo_artifacts ADD COLUMN cleanup_requested_at timestamptz;

-- rebuild_outdated: rebuild only the cells whose inputs changed (automatic
-- rebuilds); rebuild keeps meaning every desired cell of the area.
ALTER TABLE geo_areas DROP CONSTRAINT geo_areas_requested_ops_check;
ALTER TABLE geo_areas ADD CONSTRAINT geo_areas_requested_ops_check
    CHECK (requested_ops <@ ARRAY['reimport', 'rebuild', 'rebuild_outdated', 'redownload', 'redownload_if_too_old', 'delete', 'remove_osm']::text[]);

-- The refresh schedule of the task engine replaced these columns; nothing
-- reads them any more.
ALTER TABLE osm_import_regions
    DROP COLUMN update_interval,
    DROP COLUMN update_weekday,
    DROP COLUMN update_day,
    DROP COLUMN update_hour;

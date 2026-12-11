-- Reverts the offline map of areas.
--
-- Areas lose the feature offline_map; areas that had no other feature (map
-- only) are deleted. The cells and the garbage list of the offline map are
-- emptied, so nothing serves the cells of the removed areas any more.
-- Published archives stay in the offline map store (the directory
-- OFFLINE_MAP_DIR/store or the offline map bucket): nothing here can reach
-- the store. manifest_rev moves on instead of starting again: readers reload
-- the now empty manifest, and later publishes never reuse a key.

ALTER TABLE geo_areas
    DROP CONSTRAINT IF EXISTS geo_areas_offline_feature_check,
    DROP CONSTRAINT IF EXISTS geo_areas_offline_max_zoom_check,
    DROP COLUMN IF EXISTS offline_refresh_requested_at,
    DROP COLUMN IF EXISTS offline_max_zoom;

UPDATE geo_areas
   SET features = array_remove(features, 'offline_map'), updated_at = now()
 WHERE 'offline_map' = ANY (features);

DELETE FROM geo_areas WHERE cardinality(features) = 0;

TRUNCATE geo_offline_cells, geo_offline_garbage;

UPDATE geo_offline_state SET manifest_rev = manifest_rev + 1, updated_at = now();

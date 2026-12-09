-- Reverts the offline map store schema.
--
-- Archives already published stay in the offline map store (the directory
-- OFFLINE_MAP_DIR/store or the offline map bucket): nothing here can reach
-- the store. Without these tables no reader serves them. Empty the store by
-- hand after the down: a later up starts again at manifest_rev 0, so its
-- publishes would reuse keys of the old archives.

DROP TABLE IF EXISTS geo_offline_garbage;
DROP TABLE IF EXISTS geo_offline_cells;
DROP TABLE IF EXISTS geo_offline_state;

-- The missing index is there again.
DO $$ BEGIN
	ASSERT (SELECT indisvalid FROM pg_index WHERE indexrelid = 'idx_osm_pois_pass'::regclass), 'index';
END $$;
SELECT 'maintenance', 'done';

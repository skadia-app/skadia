-- What the routes without a job of their own have done, and for whom.
DO $$ BEGIN
	ASSERT (SELECT count(DISTINCT user_id) = 2 FROM activities WHERE suunto_recovery_time_h = 17), 'fields';
	ASSERT EXISTS (SELECT FROM pg_constraint WHERE conrelid = 'dem.raster_tiles'::regclass AND conname LIKE 'enforce_%'), 'heights';
END $$;
SELECT 'upkeep', 'done';

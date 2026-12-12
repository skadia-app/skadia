-- Only new imports opt in. Missing streams or tracks on an existing activity
-- do not prove that the import failed.
ALTER TABLE activities ADD COLUMN import_pending_hash text;

-- A replacement retains its old file hash until all legs succeed. A retry
-- from another import source may only supply the incoming file hash.
CREATE INDEX activities_pending_multisport_import ON activities (user_id, import_pending_hash)
    WHERE sport_type = 'multisport' AND import_pending_hash IS NOT NULL;

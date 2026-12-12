-- DATA LOSS WARNING: interrupted imports lose their retry markers.
DROP INDEX activities_pending_multisport_import;
ALTER TABLE activities DROP COLUMN import_pending_hash;

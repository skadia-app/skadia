-- Down migration for activity_original_owners.
--
-- Drops the file reference indexes. Recorded parent_type/parent_id values on
-- user_files are kept because they cannot be separated from values written
-- directly by application code.

DROP INDEX IF EXISTS idx_activities_sidecar_file_id;
DROP INDEX IF EXISTS idx_activities_file_id;
DROP INDEX IF EXISTS idx_user_files_replaced_by;

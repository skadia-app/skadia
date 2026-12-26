DROP TRIGGER trg_segment_versions_reversed ON segment_versions;
DROP FUNCTION fn_segment_versions_reversed();
DROP FUNCTION segment_version_orientation(uuid, integer, geometry);
ALTER TABLE segment_versions DROP COLUMN reversed;

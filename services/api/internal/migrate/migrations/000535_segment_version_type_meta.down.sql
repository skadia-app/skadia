-- The values of earlier versions are lost where they differ from the segment.

DROP TRIGGER trg_segment_versions_type_meta ON segment_versions;
DROP FUNCTION fn_segment_versions_type_meta();
ALTER TABLE segment_versions DROP COLUMN segment_type_meta;

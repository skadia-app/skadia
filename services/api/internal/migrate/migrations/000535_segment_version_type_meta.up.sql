-- Surface and difficulty of a segment as they were in each version. A ride
-- shows those of the version it is timed on. What earlier versions had was
-- never stored, so they get the values of today.

-- The default spares rewriting the versions of segments without details. It
-- goes again, because a missing value has to stay recognizable for the trigger.
ALTER TABLE segment_versions ADD COLUMN segment_type_meta jsonb NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE segment_versions ALTER COLUMN segment_type_meta DROP DEFAULT;

UPDATE segment_versions sv
SET segment_type_meta = s.segment_type_meta
FROM segments s
WHERE s.id = sv.segment_id AND s.segment_type_meta <> '{}'::jsonb;

-- A new version without a value, also one written by an older process or read
-- from an older export, takes that of its segment.
CREATE FUNCTION fn_segment_versions_type_meta()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.segment_type_meta IS NULL THEN
        NEW.segment_type_meta := COALESCE(
            (SELECT s.segment_type_meta FROM segments s WHERE s.id = NEW.segment_id), '{}'::jsonb);
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER trg_segment_versions_type_meta
    BEFORE INSERT ON segment_versions
    FOR EACH ROW EXECUTE FUNCTION fn_segment_versions_type_meta();

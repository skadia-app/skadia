-- Whether the line of a version runs against the first version of the segment.
-- The column has no default: an INSERT without it, from an older process or an
-- older account export, reaches the trigger as NULL and gets its value there.

ALTER TABLE segment_versions ADD COLUMN reversed boolean NOT NULL DEFAULT false;
ALTER TABLE segment_versions ALTER COLUMN reversed DROP DEFAULT;

-- Reversing a segment stores exactly the reversed line, so the latest earlier
-- version with the same or the exactly reversed line decides. That need not be
-- the version with the number before: reversing starts from the version valid
-- today, and one that starts later may have been added in between. A changed
-- line keeps the orientation of the version before it. A line equal to its own
-- reverse, and lap and checkpoint courses, have no orientation.
CREATE FUNCTION segment_version_orientation(target_segment uuid, target_number integer, line geometry)
RETURNS boolean
LANGUAGE sql
AS $$
    SELECT s.segment_type <> 'lap'
       AND s.course_kind <> 'checkpoint_sequence'
       AND COALESCE(
           (SELECT sv.reversed = ST_OrderingEquals(line, sv.track)
            FROM segment_versions sv
            WHERE sv.segment_id = target_segment
              AND sv.version_number < target_number
              AND (ST_OrderingEquals(line, sv.track) OR ST_OrderingEquals(line, ST_Reverse(sv.track)))
            ORDER BY sv.version_number DESC
            LIMIT 1),
           (SELECT sv.reversed
            FROM segment_versions sv
            WHERE sv.segment_id = target_segment
              AND sv.version_number < target_number
            ORDER BY sv.version_number DESC
            LIMIT 1),
           false)
    FROM segments s
    WHERE s.id = target_segment
$$;

-- In the order of the versions, because each one builds on those before it.
DO $$
DECLARE
    version record;
BEGIN
    FOR version IN
        SELECT sv.id, sv.segment_id, sv.version_number, sv.track
        FROM segment_versions sv
        WHERE EXISTS (
            SELECT 1
            FROM segment_versions earlier
            WHERE earlier.segment_id = sv.segment_id
              AND earlier.version_number < sv.version_number
        )
        ORDER BY sv.segment_id, sv.version_number
    LOOP
        UPDATE segment_versions
        SET reversed = true
        WHERE id = version.id
          AND segment_version_orientation(version.segment_id, version.version_number, version.track);
    END LOOP;
END
$$;

-- The kind of the course is read from segments, because the copy on the version
-- may not be filled yet.
CREATE FUNCTION fn_segment_versions_reversed()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.reversed IS NULL THEN
        NEW.reversed := COALESCE(segment_version_orientation(NEW.segment_id, NEW.version_number, NEW.track), false);
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER trg_segment_versions_reversed
    BEFORE INSERT ON segment_versions
    FOR EACH ROW EXECUTE FUNCTION fn_segment_versions_reversed();

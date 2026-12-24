-- Efforts whose driven section lies in a privacy zone of the rider. Such an
-- effort counts for others like one of a private activity. Reading the points
-- of every effort for each leaderboard would be too slow, so the decision is
-- stored, like the masked track of an activity.

ALTER TABLE segment_efforts ADD COLUMN in_privacy_zone boolean NOT NULL DEFAULT false;

-- A zone change holds this lock exclusively, everything that decides by the
-- zones of the account shares it. Take it before any lock on efforts.
CREATE FUNCTION skadia_lock_privacy_zones(p_user_id uuid, p_exclusive boolean)
RETURNS void
LANGUAGE plpgsql
VOLATILE
AS $$
BEGIN
    IF p_exclusive THEN
        PERFORM pg_advisory_xact_lock(hashtextextended('privacy_zones:' || p_user_id, 0));
    ELSE
        PERFORM pg_advisory_xact_lock_shared(hashtextextended('privacy_zones:' || p_user_id, 0));
    END IF;
END
$$;

-- skadia_segment_touches for one version. Its comment explains the limits.
CREATE FUNCTION skadia_segment_version_touches(p_segment_version_id uuid, p_area geometry)
RETURNS boolean
LANGUAGE sql
STABLE
PARALLEL SAFE
AS $$
    SELECT EXISTS (
        SELECT 1
        FROM segment_versions sv
        WHERE sv.id = p_segment_version_id
          AND (
              (
                  sv.track && p_area
                  AND ST_Length(ST_CollectionExtract(ST_Intersection(sv.track, p_area), 2)::geography) > 1
              )
              OR EXISTS (
                  SELECT 1
                  FROM course_version_controls c
                  CROSS JOIN LATERAL (SELECT GREATEST(COALESCE(c.hit_radius_m, c.area_radius_m, 0), 1) AS radius_m) r
                  WHERE c.segment_version_id = sv.id
                    AND CASE
                        WHEN c.geometry_shape IN ('point', 'circle')
                            THEN ST_DWithin(c.geom::geography, p_area::geography, r.radius_m)
                             AND ST_Area(ST_CollectionExtract(ST_Intersection(ST_Buffer(c.geom::geography, r.radius_m, 64)::geometry, p_area), 3)::geography) > 1
                        ELSE c.geom && p_area
                            AND ST_Area(ST_CollectionExtract(ST_Intersection(c.geom, p_area), 3)::geography) > 1
                    END
              )
          )
    )
$$;

CREATE OR REPLACE FUNCTION skadia_segment_touches(p_segment_id uuid, p_area geometry)
RETURNS boolean
LANGUAGE sql
VOLATILE
PARALLEL SAFE
AS $$
    SELECT EXISTS (
        SELECT 1
        FROM segment_versions sv
        WHERE sv.segment_id = p_segment_id
          AND sv.validity_basis <> 'rollback_retired'
          AND (sv.valid_until_at IS NULL OR sv.valid_until_at > clock_timestamp())
          AND skadia_segment_version_touches(sv.id, p_area)
    )
$$;

-- Does the driven section touch an active zone of the rider? The section is
-- the line through the GPS points of the effort; the duration is a whole
-- number of seconds, hence the extra one. Without points in that time, the
-- track of the activity and the shape of the segment decide. What cannot be
-- checked counts as inside; a conflict with another transaction is an error.
-- VOLATILE: each statement sees the zones as they are after waiting for the
-- lock.
CREATE FUNCTION skadia_effort_in_privacy_zone(
    p_activity_id uuid, p_user_id uuid, p_segment_version_id uuid, p_started_at timestamptz, p_elapsed_time_s integer
)
RETURNS boolean
LANGUAGE plpgsql
VOLATILE
AS $$
DECLARE
    v_zones geometry;
    v_track_touches boolean;
    v_until timestamptz := p_started_at + make_interval(secs => p_elapsed_time_s + 1);
    v_points bigint;
    v_valid boolean;
    v_driven geometry;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM user_privacy_zones WHERE user_id = p_user_id AND is_active) THEN
        RETURN false;
    END IF;
    BEGIN
        v_zones := skadia_privacy_zones_geom(p_user_id);
        -- ST_Intersects misses a line whose points are all the same.
        SELECT ST_Intersects(t.track_full, v_zones) OR ST_Intersects(ST_StartPoint(t.track_full), v_zones) INTO v_track_touches
        FROM activity_tracks t
        WHERE t.activity_id = p_activity_id;
        SELECT count(*), bool_and(s.lat BETWEEN -90 AND 90 AND s.lng BETWEEN -180 AND 180)
        INTO v_points, v_valid
        FROM activity_streams s
        WHERE s.activity_id = p_activity_id AND s.time >= p_started_at AND s.time <= v_until
          AND s.lat IS NOT NULL AND s.lng IS NOT NULL;
        IF v_points > 0 THEN
            IF NOT v_valid THEN
                RETURN true;
            END IF;
            IF NOT v_track_touches THEN
                RETURN false;
            END IF;
            SELECT CASE WHEN v_points > 1
                        THEN ST_MakeLine(ST_SetSRID(ST_MakePoint(s.lng, s.lat), 4326) ORDER BY s.time)
                        ELSE ST_Collect(ST_SetSRID(ST_MakePoint(s.lng, s.lat), 4326)) END
            INTO v_driven
            FROM activity_streams s
            WHERE s.activity_id = p_activity_id AND s.time >= p_started_at AND s.time <= v_until
              AND s.lat IS NOT NULL AND s.lng IS NOT NULL;
            RETURN COALESCE(ST_Intersects(v_driven, v_zones) OR ST_Intersects(ST_StartPoint(v_driven), v_zones), true);
        END IF;
        RETURN COALESCE(v_track_touches, false)
            OR COALESCE(skadia_segment_version_touches(p_segment_version_id, v_zones), true);
    EXCEPTION
        WHEN data_exception OR internal_error THEN
            RETURN true;
    END;
END
$$;

-- A trigger, because efforts are written in several places and a forgotten
-- one would make an effort public without any error.
CREATE FUNCTION segment_efforts_set_privacy_zone()
RETURNS trigger
LANGUAGE plpgsql
VOLATILE
AS $$
BEGIN
    PERFORM skadia_lock_privacy_zones(NEW.user_id, false);
    NEW.in_privacy_zone := skadia_effort_in_privacy_zone(
        NEW.activity_id, NEW.user_id, NEW.segment_version_id, NEW.started_at, NEW.elapsed_time_s);
    RETURN NEW;
END
$$;

CREATE TRIGGER trg_segment_efforts_privacy_zone
    BEFORE INSERT OR UPDATE OF activity_id, user_id, segment_version_id, started_at, elapsed_time_s
    ON segment_efforts
    FOR EACH ROW EXECUTE FUNCTION segment_efforts_set_privacy_zone();

CREATE OR REPLACE FUNCTION fn_segment_versions_validity_defaults()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    boundary timestamptz;
    snapshot_segment_type text;
    snapshot_sport_group text;
    snapshot_allowed_predicates jsonb;
    snapshot_bidirectional boolean;
    snapshot_visibility text;
    snapshot_elevation_kind text;
    snapshot_climb_type text;
    snapshot_terrain_type text;
BEGIN
    NEW.matching_contract_key := COALESCE(NULLIF(NEW.matching_contract_key, ''), 'course_gps_v1');
    NEW.matching_contract_version := COALESCE(NEW.matching_contract_version, 1);
    NEW.published_at := COALESCE(NEW.published_at, NOW());

    IF NEW.eligibility_segment_type IS NULL
       OR NEW.eligibility_sport_group IS NULL
       OR NEW.eligibility_allowed_predicates_set IS NULL
       OR NEW.eligibility_bidirectional IS NULL
       OR NEW.eligibility_visibility IS NULL
       OR NEW.eligibility_elevation_kind IS NULL
       OR NULLIF(NEW.climb_type, '') IS NULL
       OR NULLIF(NEW.terrain_type, '') IS NULL THEN
        SELECT s.segment_type,
               s.sport_group,
               s.allowed_predicates,
               s.bidirectional,
               COALESCE(s.visibility, 'public'),
               s.elevation_kind,
               COALESCE(NULLIF(s.climb_type, ''), 'standard'),
               COALESCE(NULLIF(s.terrain_type, ''), 'standard')
        INTO snapshot_segment_type,
             snapshot_sport_group,
             snapshot_allowed_predicates,
             snapshot_bidirectional,
             snapshot_visibility,
             snapshot_elevation_kind,
             snapshot_climb_type,
             snapshot_terrain_type
        FROM segments s
        WHERE s.id = NEW.segment_id;

        NEW.eligibility_segment_type := COALESCE(NEW.eligibility_segment_type, snapshot_segment_type, 'standard');
        NEW.eligibility_sport_group := COALESCE(NEW.eligibility_sport_group, snapshot_sport_group, 'generic');
        NEW.eligibility_bidirectional := COALESCE(NEW.eligibility_bidirectional, snapshot_bidirectional, true);
        NEW.eligibility_visibility := COALESCE(NEW.eligibility_visibility, snapshot_visibility, 'public');
        NEW.eligibility_elevation_kind := COALESCE(NEW.eligibility_elevation_kind, snapshot_elevation_kind, 'flat');
        NEW.climb_type := COALESCE(NULLIF(NEW.climb_type, ''), snapshot_climb_type, 'standard');
        NEW.terrain_type := COALESCE(NULLIF(NEW.terrain_type, ''), snapshot_terrain_type, 'standard');

        IF NEW.eligibility_allowed_predicates_set IS NULL THEN
            IF NEW.eligibility_allowed_predicates IS NOT NULL THEN
                NEW.eligibility_allowed_predicates_set := true;
            ELSE
                NEW.eligibility_allowed_predicates := snapshot_allowed_predicates;
                NEW.eligibility_allowed_predicates_set := (snapshot_allowed_predicates IS NOT NULL);
            END IF;
        END IF;
    END IF;

    -- A replacement can be the first period even with a later number.
    -- During import the following period may already have been inserted.
    IF NEW.valid_from_at IS NULL AND (NEW.version_number = 1 OR NOT EXISTS (
        SELECT FROM segment_versions sv
        WHERE sv.segment_id = NEW.segment_id
          AND sv.matching_contract_key = NEW.matching_contract_key
          AND sv.matching_contract_version = NEW.matching_contract_version
          AND sv.validity_basis <> 'rollback_retired'
          AND (NEW.valid_until_at IS NULL OR sv.valid_from_at IS NULL OR sv.valid_from_at < NEW.valid_until_at)
    )) THEN
        NEW.validity_basis := COALESCE(NULLIF(NEW.validity_basis, ''), 'unknown_start');
    ELSIF NEW.valid_from_at IS NULL AND COALESCE(NEW.validity_basis, '') <> 'rollback_retired' THEN
        NEW.valid_from_at := NEW.published_at;
        IF NEW.validity_basis IS NULL OR NEW.validity_basis = 'unknown_start' THEN
            NEW.validity_basis := 'editor_asserted';
        END IF;
    END IF;

    IF NEW.valid_from_at IS NOT NULL AND COALESCE(NEW.validity_basis, '') <> 'rollback_retired' THEN
        boundary := NEW.valid_from_at;

        UPDATE segment_versions
        SET valid_until_at = boundary
        WHERE segment_id = NEW.segment_id
          AND matching_contract_key = NEW.matching_contract_key
          AND matching_contract_version = NEW.matching_contract_version
          AND validity_basis <> 'rollback_retired'
          AND version_number < NEW.version_number
          AND (valid_from_at IS NULL OR valid_from_at < boundary)
          AND (valid_until_at IS NULL OR valid_until_at > boundary);
    END IF;

    RETURN NEW;
END;
$$;

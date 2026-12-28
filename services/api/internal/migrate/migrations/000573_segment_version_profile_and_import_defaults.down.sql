-- Restore previous trigger function, eligibility column defaults, and remove
-- per-version climb_type and terrain_type.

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
    snapshot_defaults_missing boolean;
BEGIN
    NEW.matching_contract_key := COALESCE(NULLIF(NEW.matching_contract_key, ''), 'course_gps_v1');
    NEW.matching_contract_version := COALESCE(NEW.matching_contract_version, 1);
    NEW.published_at := COALESCE(NEW.published_at, NOW());

    snapshot_defaults_missing := (
        NEW.eligibility_segment_type = 'standard'
        AND NEW.eligibility_sport_group = 'generic'
        AND NEW.eligibility_allowed_predicates IS NULL
        AND NEW.eligibility_allowed_predicates_set = false
        AND NEW.eligibility_bidirectional = true
        AND NEW.eligibility_visibility = 'public'
        AND NEW.eligibility_elevation_kind = 'flat'
    );

    IF snapshot_defaults_missing
       OR NEW.eligibility_segment_type IS NULL
       OR NEW.eligibility_sport_group IS NULL
       OR NEW.eligibility_bidirectional IS NULL
       OR NEW.eligibility_visibility IS NULL
       OR NEW.eligibility_elevation_kind IS NULL
       OR (NEW.eligibility_allowed_predicates IS NULL AND NEW.eligibility_allowed_predicates_set = false) THEN
        SELECT s.segment_type,
               s.sport_group,
               s.allowed_predicates,
               s.bidirectional,
               COALESCE(s.visibility, 'public'),
               s.elevation_kind
        INTO snapshot_segment_type,
             snapshot_sport_group,
             snapshot_allowed_predicates,
             snapshot_bidirectional,
             snapshot_visibility,
             snapshot_elevation_kind
        FROM segments s
        WHERE s.id = NEW.segment_id;

        IF snapshot_defaults_missing THEN
            NEW.eligibility_segment_type := COALESCE(snapshot_segment_type, 'standard');
            NEW.eligibility_sport_group := COALESCE(snapshot_sport_group, 'generic');
            NEW.eligibility_bidirectional := COALESCE(snapshot_bidirectional, true);
            NEW.eligibility_visibility := COALESCE(snapshot_visibility, 'public');
            NEW.eligibility_elevation_kind := COALESCE(snapshot_elevation_kind, 'flat');
            NEW.eligibility_allowed_predicates := snapshot_allowed_predicates;
            NEW.eligibility_allowed_predicates_set := (snapshot_allowed_predicates IS NOT NULL);
        ELSE
            NEW.eligibility_segment_type := COALESCE(NEW.eligibility_segment_type, snapshot_segment_type, 'standard');
            NEW.eligibility_sport_group := COALESCE(NEW.eligibility_sport_group, snapshot_sport_group, 'generic');
            NEW.eligibility_bidirectional := COALESCE(NEW.eligibility_bidirectional, snapshot_bidirectional, true);
            NEW.eligibility_visibility := COALESCE(NEW.eligibility_visibility, snapshot_visibility, 'public');
            NEW.eligibility_elevation_kind := COALESCE(NEW.eligibility_elevation_kind, snapshot_elevation_kind, 'flat');
            IF NEW.eligibility_allowed_predicates IS NULL AND NEW.eligibility_allowed_predicates_set = false THEN
                NEW.eligibility_allowed_predicates := snapshot_allowed_predicates;
                NEW.eligibility_allowed_predicates_set := (snapshot_allowed_predicates IS NOT NULL);
            END IF;
        END IF;
    END IF;

    IF NEW.version_number = 1 AND NEW.valid_from_at IS NULL THEN
        NEW.validity_basis := COALESCE(NULLIF(NEW.validity_basis, ''), 'unknown_start');
    ELSIF NEW.valid_from_at IS NULL THEN
        NEW.valid_from_at := NEW.published_at;
        IF NEW.validity_basis IS NULL OR NEW.validity_basis = 'unknown_start' THEN
            NEW.validity_basis := 'editor_asserted';
        END IF;
    END IF;

    IF NEW.valid_from_at IS NOT NULL THEN
        boundary := NEW.valid_from_at;

        UPDATE segment_versions
        SET valid_until_at = boundary
        WHERE segment_id = NEW.segment_id
          AND matching_contract_key = NEW.matching_contract_key
          AND matching_contract_version = NEW.matching_contract_version
          AND version_number < NEW.version_number
          AND (valid_from_at IS NULL OR valid_from_at < boundary)
          AND (valid_until_at IS NULL OR valid_until_at > boundary);
    END IF;

    RETURN NEW;
END;
$$;

-- The generated account view includes both profile columns.
SELECT skadia_rules.release('segment_versions');

ALTER TABLE segment_versions
    ALTER COLUMN eligibility_segment_type SET DEFAULT 'standard',
    ALTER COLUMN eligibility_sport_group SET DEFAULT 'generic',
    ALTER COLUMN eligibility_allowed_predicates_set SET DEFAULT false,
    ALTER COLUMN eligibility_bidirectional SET DEFAULT true,
    ALTER COLUMN eligibility_visibility SET DEFAULT 'public',
    ALTER COLUMN eligibility_elevation_kind SET DEFAULT 'flat',
    DROP CONSTRAINT IF EXISTS segment_versions_profile_nonempty_chk,
    DROP COLUMN IF EXISTS climb_type,
    DROP COLUMN IF EXISTS terrain_type;

UPDATE skadia_rules.predicate_revision SET digest = '789cf843fbf8b15a9a84415f6e92fd81';
SELECT skadia_rules.restore();

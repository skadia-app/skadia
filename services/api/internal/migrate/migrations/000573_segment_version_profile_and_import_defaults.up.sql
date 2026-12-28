-- Store climb_type and terrain_type on each segment version, preserve explicit
-- eligibility values during account import, and keep rollback_retired versions
-- from closing active validity windows on insert.

ALTER TABLE segment_versions
    ADD COLUMN climb_type TEXT NOT NULL DEFAULT 'standard',
    ADD COLUMN terrain_type TEXT NOT NULL DEFAULT 'standard';

ALTER TABLE segment_versions
    ALTER COLUMN climb_type DROP DEFAULT,
    ALTER COLUMN terrain_type DROP DEFAULT,
    ALTER COLUMN eligibility_segment_type DROP DEFAULT,
    ALTER COLUMN eligibility_sport_group DROP DEFAULT,
    ALTER COLUMN eligibility_allowed_predicates_set DROP DEFAULT,
    ALTER COLUMN eligibility_bidirectional DROP DEFAULT,
    ALTER COLUMN eligibility_visibility DROP DEFAULT,
    ALTER COLUMN eligibility_elevation_kind DROP DEFAULT;

ALTER TABLE segment_versions
    ADD CONSTRAINT segment_versions_profile_nonempty_chk
    CHECK (climb_type <> '' AND terrain_type <> '');

-- Backfill climb_type and terrain_type without touching the validity timeline.
-- Today's version takes the segment's values (NULL/empty counts as standard).
-- Earlier versions take before_snapshot.segment from the revision that created
-- the chronologically next valid version, falling back to today's values with
-- uphill/downhill swapped when reversed relative to today's version.
WITH reference_version AS (
    SELECT s.id AS segment_id,
           ref_sv.id AS version_id,
           ref_sv.reversed AS reversed
    FROM segments s
    LEFT JOIN LATERAL (
        SELECT sv.id, sv.reversed
        FROM segment_versions sv
        WHERE sv.segment_id = s.id
          AND sv.matching_contract_key = CASE
              WHEN s.course_kind = 'checkpoint_sequence' THEN 'checkpoint_sequence_v1'
              ELSE 'course_gps_v1'
          END
          AND sv.matching_contract_version = 1
          AND sv.validity_basis <> 'rollback_retired'
        ORDER BY (
            (sv.valid_from_at IS NULL OR sv.valid_from_at <= NOW())
            AND (sv.valid_until_at IS NULL OR NOW() < sv.valid_until_at)
        ) DESC,
        (sv.valid_from_at IS NULL OR sv.valid_from_at <= NOW()) DESC,
        CASE
            WHEN sv.valid_from_at IS NULL OR sv.valid_from_at <= NOW()
                THEN COALESCE(sv.valid_from_at, '-infinity'::timestamptz)
        END DESC NULLS LAST,
        CASE
            WHEN sv.valid_from_at > NOW() THEN sv.valid_from_at
        END ASC NULLS LAST,
        sv.version_number DESC
        LIMIT 1
    ) ref_sv ON true
),
timeline AS (
    SELECT sv.id,
           sv.segment_id,
           LEAD(sv.id) OVER (
               PARTITION BY sv.segment_id
               ORDER BY sv.valid_from_at NULLS FIRST, sv.version_number
           ) AS next_version_id
    FROM segment_versions sv
    JOIN segments s ON s.id = sv.segment_id
    WHERE sv.matching_contract_key = CASE
              WHEN s.course_kind = 'checkpoint_sequence' THEN 'checkpoint_sequence_v1'
              ELSE 'course_gps_v1'
          END
      AND sv.matching_contract_version = 1
      AND sv.validity_basis <> 'rollback_retired'
),
-- Expand each pair of snapshots once. Keep only the profile at first creation.
created_versions AS MATERIALIZED (
    SELECT DISTINCT ON (r.segment_id, added.version_id)
           r.segment_id, added.version_id,
           r.before_snapshot #>> '{segment,climb_type}' AS climb_type,
           r.before_snapshot #>> '{segment,terrain_type}' AS terrain_type
    FROM segment_version_revisions r
    CROSS JOIN LATERAL (
        SELECT elem->>'id' AS version_id
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.after_snapshot->'versions') = 'array'
                                      THEN r.after_snapshot->'versions' ELSE '[]'::jsonb END) elem
        EXCEPT
        SELECT elem->>'id'
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.before_snapshot->'versions') = 'array'
                                      THEN r.before_snapshot->'versions' ELSE '[]'::jsonb END) elem
    ) added
    ORDER BY r.segment_id, added.version_id, r.created_at, r.id
),
resolved AS (
    SELECT sv.id,
           CASE
               WHEN sv.id = rv.version_id THEN COALESCE(NULLIF(s.climb_type, ''), 'standard')
               WHEN next_rev.version_id IS NOT NULL THEN COALESCE(NULLIF(next_rev.climb_type, ''), 'standard')
               WHEN rv.version_id IS NOT NULL AND sv.reversed <> rv.reversed THEN
                   CASE COALESCE(NULLIF(s.climb_type, ''), 'standard')
                       WHEN 'bergauf' THEN 'bergab'
                       WHEN 'bergab' THEN 'bergauf'
                       ELSE COALESCE(NULLIF(s.climb_type, ''), 'standard')
                   END
               ELSE COALESCE(NULLIF(s.climb_type, ''), 'standard')
           END AS resolved_climb_type,
           CASE
               WHEN sv.id = rv.version_id THEN COALESCE(NULLIF(s.terrain_type, ''), 'standard')
               WHEN next_rev.version_id IS NOT NULL THEN COALESCE(NULLIF(next_rev.terrain_type, ''), 'standard')
               ELSE COALESCE(NULLIF(s.terrain_type, ''), 'standard')
           END AS resolved_terrain_type
    FROM segment_versions sv
    JOIN segments s ON s.id = sv.segment_id
    LEFT JOIN reference_version rv ON rv.segment_id = sv.segment_id
    LEFT JOIN timeline tl ON tl.id = sv.id
    LEFT JOIN created_versions next_rev
      ON next_rev.segment_id = sv.segment_id AND next_rev.version_id = tl.next_version_id::text
)
UPDATE segment_versions sv
SET climb_type = resolved.resolved_climb_type,
    terrain_type = resolved.resolved_terrain_type
FROM resolved
WHERE sv.id = resolved.id
  AND (
      sv.climb_type IS DISTINCT FROM resolved.resolved_climb_type
      OR sv.terrain_type IS DISTINCT FROM resolved.resolved_terrain_type
  );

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

    IF NEW.version_number = 1 AND NEW.valid_from_at IS NULL THEN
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

-- The account rules treat both profile fields as editable version content.
UPDATE skadia_rules.predicate_revision SET digest = '190d49727042179a7c3c38abb7a920c1';

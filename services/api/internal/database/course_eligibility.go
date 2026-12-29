package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	courseEligibilityAdapterKey     = "legacy_segment_adapter_v1"
	courseEligibilityAdapterVersion = 1
)

// segmentVersionPeriod is the time a segment version applies to.
type segmentVersionPeriod struct {
	from, until *time.Time
}

// syncActiveSegmentVersionEligibilitySnapshotTx copies the settings of the
// segment into the version valid at the given database instant and returns its
// period, or nil when no version is valid then.
func syncActiveSegmentVersionEligibilitySnapshotTx(ctx context.Context, tx pgx.Tx, segmentID string, at time.Time) (*segmentVersionPeriod, error) {
	var period segmentVersionPeriod
	err := tx.QueryRow(ctx, `
		WITH current_segment AS (
			SELECT segment_type,
			       sport_group,
			       allowed_predicates,
			       (allowed_predicates IS NOT NULL) AS allowed_predicates_set,
			       bidirectional,
			       elevation_kind,
			       COALESCE(NULLIF(climb_type, ''), 'standard') AS climb_type,
			       COALESCE(NULLIF(terrain_type, ''), 'standard') AS terrain_type,
			       COALESCE(segment_type_meta, '{}'::jsonb) AS segment_type_meta
			FROM segments
			WHERE id = $1
		),
		active_version AS (
			SELECT id
			FROM segment_versions
			WHERE segment_id = $1
			  AND matching_contract_key = 'course_gps_v1'
			  AND matching_contract_version = 1
			  AND validity_basis <> 'rollback_retired'
			  AND `+segmentVersionValidAtSQL("$2")+`
			ORDER BY COALESCE(valid_from_at, '-infinity'::timestamptz) DESC,
			         version_number DESC
			LIMIT 1
		)
		UPDATE segment_versions sv
		SET eligibility_segment_type = cs.segment_type,
		    eligibility_sport_group = cs.sport_group,
		    eligibility_allowed_predicates = cs.allowed_predicates,
		    eligibility_allowed_predicates_set = cs.allowed_predicates_set,
		    eligibility_bidirectional = cs.bidirectional,
		    eligibility_elevation_kind = cs.elevation_kind,
		    climb_type = cs.climb_type,
		    terrain_type = cs.terrain_type,
		    segment_type_meta = cs.segment_type_meta
		FROM current_segment cs, active_version av
		WHERE sv.id = av.id
		RETURNING sv.valid_from_at, sv.valid_until_at
	`, segmentID, at).Scan(&period.from, &period.until)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sync active segment version eligibility snapshot: %w", err)
	}
	return &period, nil
}

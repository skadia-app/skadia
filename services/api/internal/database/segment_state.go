package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	ErrSegmentChanged             = errors.New("the segment has changed")
	ErrSegmentStateRequired       = errors.New("segment state is required")
	ErrSegmentVersionsReadOnly    = errors.New("no current version or a future version exists")
	ErrLapSegmentCannotBeReversed = errors.New("lap segments cannot be reversed")
)

type segmentEditState struct {
	token              string
	readOnly           bool
	currentValidFromAt *time.Time
}

// readSegmentEditState uses the response snapshot for reads and the instant
// after locking the segment for writes. Only editors may receive the token.
// Keep rides, grants and editorial text such as the name out of the input.
func readSegmentEditState(ctx context.Context, q dbQueryer, segmentID, viewerID string, admin bool, at *time.Time) (segmentEditState, error) {
	var state segmentEditState
	var values, rawPredicates, meta []byte
	var retiredIDs []string
	err := q.QueryRow(ctx, `
		SELECT s.allowed_predicates, s.segment_type_meta,
		       jsonb_build_array(s.segment_type, s.bidirectional, s.terrain_type, s.climb_type, s.elevation_kind,
		                         s.visibility, s.access_scope_id, periods.versions),
		       NOT COALESCE(periods.current, false) OR COALESCE(periods.future, false),
		       periods.current_valid_from_at,
		       COALESCE((
		         SELECT array_agg(sv.id::text ORDER BY sv.id)
		         FROM segment_versions sv
		         WHERE sv.segment_id = s.id
		           AND sv.validity_basis = 'rollback_retired'
		       ), ARRAY[]::text[])
		FROM segments s
		CROSS JOIN LATERAL (
		  SELECT jsonb_agg(jsonb_build_array(sv.id, extract(epoch FROM sv.valid_from_at),
		                     extract(epoch FROM sv.valid_until_at), sv.change_note, gv.group_id,
		                     sv.reversed, (`+segmentVersionValidAtSQL("instant.at")+`)) ORDER BY sv.id) AS versions,
		         bool_or(`+segmentVersionValidAtSQL("instant.at")+`) AS current,
		         bool_or(sv.valid_from_at > instant.at) AS future,
		         MAX(sv.valid_from_at) FILTER (WHERE `+segmentVersionValidAtSQL("instant.at")+`) AS current_valid_from_at
		  FROM segment_versions sv
		  CROSS JOIN (SELECT COALESCE($4::timestamptz, NOW()) AS at) instant
		  `+currentLeaderboardGroupJoin("sv.id", "gv")+`
		  WHERE sv.segment_id = s.id AND `+segmentTimelineFilterSQL()+`
		) periods
		WHERE s.id = $1 AND ($3 OR s.created_by = NULLIF($2,'')::uuid)
	`, segmentID, viewerID, admin, at).Scan(&rawPredicates, &meta, &values, &state.readOnly, &state.currentValidFromAt, &retiredIDs)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("read segment edit state: %w", err)
	}
	predicates, err := decodeSegmentPredicates(rawPredicates)
	if err != nil {
		return state, err
	}
	var sports []string
	if predicates != nil {
		sports = segmentPredicateKeys(predicates)
	}
	details, err := segmentWayDetailValues(meta)
	if err != nil {
		return state, err
	}
	parts := []any{json.RawMessage(values), sports, details}
	if len(retiredIDs) > 0 {
		parts = append(parts, retiredIDs)
	}
	raw, err := json.Marshal(parts)
	if err != nil {
		return state, err
	}
	digest := sha256.Sum256(raw)
	state.token = hex.EncodeToString(digest[:])
	return state, nil
}

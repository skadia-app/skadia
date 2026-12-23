package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// SegmentTypeLap is a closed course that is timed from one pass of its start to the next.
const SegmentTypeLap = "lap"

const (
	lapMaxGapM    = 50  // largest gap between the ends of a line that is closed to a lap
	lapMinLengthM = 150 // passes of the finish on a shorter course cannot be told apart
)

// ErrLapCourseTooShort says that a line is too short for a lap course.
var ErrLapCourseTooShort = fmt.Errorf("%w: a lap course must be at least %d m long", ErrSegmentValidation, lapMinLengthM)

// ErrSegmentTypeChangeUnsupported says that a segment cannot become a lap course, or a lap course something else.
var ErrSegmentTypeChangeUnsupported = errors.New("the type lap cannot be set or removed later")

func checkSegmentTypeChange(from, to string) error {
	if from != to && (from == SegmentTypeLap || to == SegmentTypeLap) {
		return ErrSegmentTypeChangeUnsupported
	}
	return nil
}

// fixLapFields gives the snapshot of a lap course the values that every one has,
// see segmentChanges.fixLapFields.
func (s *SegmentVersionSnapshot) fixLapFields() {
	s.Segment.Bidirectional = false
	s.Segment.SegmentTypeMeta = lapTypeMeta(s.Segment.SegmentTypeMeta)
	for i := range s.Versions {
		s.Versions[i].EligibilityBidirectional = false
	}
}

// lapTypeMeta drops a finish point: a lap course finishes at the start of its line.
func lapTypeMeta(raw json.RawMessage) json.RawMessage {
	var meta map[string]json.RawMessage
	if json.Unmarshal(raw, &meta) != nil {
		return raw
	}
	delete(meta, "finish_lat")
	delete(meta, "finish_lng")
	stripped, err := json.Marshal(meta)
	if err != nil {
		return raw
	}
	return stripped
}

// normalizeSegmentTrackForType closes the line of a lap course, which must be
// long enough, and leaves other lines as they are.
func normalizeSegmentTrackForType(ctx context.Context, q Querier, segmentType, trackGeoJSON string) (string, error) {
	if segmentType != SegmentTypeLap {
		return trackGeoJSON, nil
	}
	var gapM, lengthM float64
	if err := q.QueryRow(ctx, `
		SELECT ST_Distance(ST_StartPoint(track)::geography, ST_EndPoint(track)::geography), ST_Length(track::geography)
		FROM (SELECT ST_SetSRID(ST_GeomFromGeoJSON($1), 4326) AS track) line`, trackGeoJSON).Scan(&gapM, &lengthM); err != nil {
		return "", fmt.Errorf("measure lap track: %w", err)
	}
	if gapM > lapMaxGapM {
		return "", fmt.Errorf("%w: lap segment must be a closed loop; start-end gap is %.0fm (max %dm)", ErrSegmentValidation, gapM, lapMaxGapM)
	}
	if gapM+lengthM < lapMinLengthM {
		return "", ErrLapCourseTooShort
	}
	if gapM <= 0.1 {
		return trackGeoJSON, nil
	}
	var normalized string
	if err := q.QueryRow(ctx, `
		SELECT ST_AsGeoJSON(
			ST_AddPoint(
				ST_SetSRID(ST_GeomFromGeoJSON($1), 4326),
				ST_StartPoint(ST_SetSRID(ST_GeomFromGeoJSON($1), 4326))
			)
		)`, trackGeoJSON).Scan(&normalized); err != nil {
		return "", fmt.Errorf("auto-close lap track: %w", err)
	}
	return normalized, nil
}

// LapCourseLine returns the line that a lap course created from the track has,
// with its ends and its length. A line that cannot be closed is an
// ErrSegmentValidation.
func (db *DB) LapCourseLine(ctx context.Context, trackGeoJSON string) (string, *SegmentEndpoints, error) {
	line, err := normalizeSegmentTrackForType(ctx, db.Pool, SegmentTypeLap, trackGeoJSON)
	if err != nil {
		return "", nil, err
	}
	var ep SegmentEndpoints
	if err := db.Pool.QueryRow(ctx, `
		SELECT `+segmentEndpointColumns+`
		FROM (SELECT ST_SetSRID(ST_GeomFromGeoJSON($1), 4326) AS track) line`, line,
	).Scan(&ep.StartLat, &ep.StartLng, &ep.EndLat, &ep.EndLng, &ep.LengthM); err != nil {
		return "", nil, fmt.Errorf("measure lap course line: %w", err)
	}
	return line, &ep, nil
}

// LapCourseAcceptsBucket tells whether a lap course created with these sports
// times activities of the trait bucket.
func LapCourseAcceptsBucket(sportGroup string, allowed []sport.Predicate, bucketKey string) (bool, error) {
	predicates, group, err := segmentSportsForCreate(SegmentTypeLap, sportGroup, allowed)
	if err != nil {
		return false, err
	}
	for _, row := range sport.CourseEligibilityRowsForSegment(sport.CourseEligibilityInput{
		TargetKind:           "segment",
		SegmentType:          SegmentTypeLap,
		SportGroup:           group,
		AllowedPredicates:    predicates,
		AllowedPredicatesSet: predicates != nil,
	}) {
		if row.ActivityTraitBucketKey == bucketKey && row.MatchAllowed {
			return true, nil
		}
	}
	return false, nil
}

// LapCourseSupportsBucket tells whether a lap course for every sport that can be
// selected times activities of the trait bucket. A lap course without a
// selection also times other sports.
func LapCourseSupportsBucket(bucketKey string) (bool, error) {
	return LapCourseAcceptsBucket("", everySegmentPredicateForType(SegmentTypeLap), bucketKey)
}

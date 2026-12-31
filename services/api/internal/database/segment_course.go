package database

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// SegmentCourseInvalid is also a fixed, translatable file import diagnostic.
type SegmentCourseInvalid string

func (e SegmentCourseInvalid) Error() string { return "invalid segment course: " + string(e) }
func (e SegmentCourseInvalid) Unwrap() error { return ErrSegmentValidation }

// SegmentEndpointProximityM is the matching radius at either endpoint.
// A new course must be longer so its start alone cannot also count as its end.
const SegmentEndpointProximityM = 40.0

const maxSegmentCoursePoints = 100_000

type segmentCourse struct {
	track      string
	line       orb.LineString
	points     int
	distinct   bool
	outOfRange bool
	distance   float64
}

// Decode coordinates before passing the geometry to the database. A null
// coordinate must not silently become zero. Only the horizontal line is stored.
func decodeSegmentCourse(raw string) (segmentCourse, error) {
	var line struct {
		Type        string       `json:"type"`
		Coordinates [][]*float64 `json:"coordinates"`
	}
	if json.Unmarshal([]byte(raw), &line) != nil || line.Type != "LineString" {
		return segmentCourse{}, SegmentCourseInvalid("coordinates")
	}
	c := segmentCourse{points: len(line.Coordinates)}
	if c.points < 2 {
		return c, SegmentCourseInvalid("too_few_points")
	}
	for _, p := range line.Coordinates {
		if len(p) < 2 || len(p) > 3 || p[0] == nil || p[1] == nil || (len(p) == 3 && p[2] == nil) {
			return c, SegmentCourseInvalid("coordinates")
		}
		c.outOfRange = c.outOfRange || *p[0] < -180 || *p[0] > 180 || *p[1] < -90 || *p[1] > 90
		first := line.Coordinates[0]
		c.distinct = c.distinct || *p[0] != *first[0] || *p[1] != *first[1]
	}
	c.line = geo.LineStringFromLatLng(line.Coordinates, func(p []*float64) (float64, float64) { return *p[1], *p[0] })
	track, err := geo.MarshalGeoJSON(c.line)
	c.track = string(track)
	return c, err
}

func (c *segmentCourse) validate(ctx context.Context, q Querier) error {
	if c.outOfRange {
		return SegmentCourseInvalid("coordinates")
	}
	if c.points > maxSegmentCoursePoints {
		return SegmentCourseInvalid("too_many_points")
	}
	if !c.distinct {
		return SegmentCourseInvalid("too_few_points")
	}
	if err := q.QueryRow(ctx, `SELECT ST_Length(ST_SetSRID(ST_GeomFromGeoJSON($1),4326)::geography)`, c.track).Scan(&c.distance); err != nil {
		return fmt.Errorf("measure segment course: %w", err)
	}
	if c.distance <= SegmentEndpointProximityM {
		return SegmentCourseInvalid("too_short")
	}
	return nil
}

func newSegmentCourse(ctx context.Context, q Querier, raw string) (segmentCourse, error) {
	c, err := decodeSegmentCourse(raw)
	if err != nil {
		return c, err
	}
	err = c.validate(ctx, q)
	return c, err
}

type SegmentCourseLocked string

func (e SegmentCourseLocked) Error() string { return "segment course cannot be edited: " + string(e) }

func segmentCourseField(oldM, newM float64) model.SegmentFieldChange {
	return model.SegmentFieldChange{Field: "course", Concerns: model.SegmentChangeConcernsWay, Old: oldM, New: newM}
}

func setSegmentCourseDistanceTx(ctx context.Context, tx pgx.Tx, id string, distance float64) error {
	if _, err := tx.Exec(ctx, `UPDATE segments SET distance_m=$2,elevation_gain_m=NULL WHERE id=$1`, id, distance); err != nil {
		return fmt.Errorf("save segment course length: %w", err)
	}
	return nil
}

// A nil course means the submitted line is already current. Check that
// before applying the length and point limits to legacy courses.
func changedSegmentCourse(ctx context.Context, tx pgx.Tx, raw string, active segmentLineSummary) (*segmentCourse, error) {
	course, err := decodeSegmentCourse(raw)
	if err != nil {
		return nil, err
	}
	// Different point counts rule out both directions without asking the
	// database to parse or hash a potentially oversized submission.
	if course.points == active.pointCount {
		var digest string
		if err := tx.QueryRow(ctx, `SELECT `+segmentTrackHashSQL("ST_SetSRID(ST_GeomFromGeoJSON($1),4326)"), course.track).Scan(&digest); err != nil {
			return nil, fmt.Errorf("compare segment course: %w", err)
		}
		switch digest {
		case active.TrackSHA256:
			return nil, nil
		case active.reverseSHA256:
			return nil, SegmentCourseInvalid("reversed")
		}
	}
	if err := course.validate(ctx, tx); err != nil {
		return nil, err
	}
	return &course, nil
}

// ChangeSegmentCourse checks the complete proposed line under the owner lock.
// A replay of today's line succeeds even for a legacy course below the limit.
func (db *DB) ChangeSegmentCourse(ctx context.Context, id, user string, request model.SegmentCourseUpdate) (*model.UpdatedSegment, error) {
	return db.changeSegmentCourse(ctx, id, user, request, SegmentEffortAttempts)
}

func (db *DB) changeSegmentCourse(ctx context.Context, id, user string, request model.SegmentCourseUpdate, attempts int) (*model.UpdatedSegment, error) {
	return db.mutateSegmentTimeline(ctx, id, user, attempts, func(tx pgx.Tx) (*string, error) {
		return db.applySegmentCourseChangeTx(ctx, tx, id, user, request)
	})
}

func (db *DB) applySegmentCourseChangeTx(ctx context.Context, tx pgx.Tx, id, user string, request model.SegmentCourseUpdate) (*string, error) {
	_, state, now, err := lockOwnerSegmentWithStateTx(ctx, tx, id, user, request.State)
	if err != nil {
		return nil, err
	}
	if state.courseLockedReason != "" {
		return nil, SegmentCourseLocked(state.courseLockedReason)
	}
	before, err := LoadSegmentVersionSnapshotTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	active := before.currentLine(now)
	if active == nil {
		return nil, errNoSegmentVersionToday
	}
	course, err := changedSegmentCourse(ctx, tx, request.GeoJSONTrack, active.segmentLineSummary)
	if err != nil || course == nil {
		return nil, err
	}
	change, err := parseSegmentVersionChange(request.VersionChange)
	if err != nil {
		return nil, err
	}
	if !change.answered {
		return nil, segmentChangeKindRequiredTx(ctx, tx, id, state, segmentChange{way: true, fields: []model.SegmentFieldChange{segmentCourseField(active.DistanceM, course.distance)}})
	}
	if err := validateNewSegmentVersionStart(state, change, now); err != nil {
		return nil, err
	}
	if err := setSegmentCourseDistanceTx(ctx, tx, id, course.distance); err != nil {
		return nil, err
	}
	operation := "course_change"
	if !change.newVersion {
		operation = "course_correction"
	}
	res, err := db.createSegmentFollowUpVersionTx(ctx, tx, segmentFollowUpVersionInput{
		SegmentID: id, ActorUserID: user, Now: now, Before: before, Operation: operation, Reason: operation,
		TrackGeoJSON: course.track, CourseOnly: true, Correction: !change.newVersion,
		ValidFromAt: change.validFromAt, ChangeNote: change.note, EquivalenceDecision: change.equivalenceDecision,
		Recalculate: true, PrivacyZoneConfirmed: request.PrivacyZoneConfirmed,
	})
	return res.RecalculationRunID, err
}

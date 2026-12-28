package database

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/geo"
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
	track, err := geo.MarshalGeoJSON(geo.LineStringFromLatLng(line.Coordinates, func(p []*float64) (float64, float64) { return *p[1], *p[0] }))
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

package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type mapPassageControl struct {
	Center  [2]float64 // longitude, latitude
	RadiusM float64
}

type mapPassageCourse struct {
	forward, reverse []model.CheckpointControl
	key              string
	boxes            [][2]*[4]float64
}

func newMapPassageCourse(controls []mapPassageControl) (mapPassageCourse, error) {
	if len(controls) < 2 || len(controls) > 20 {
		return mapPassageCourse{}, fmt.Errorf("%w: expected 2 to 20 map controls", ErrSegmentValidation)
	}
	forward := make([]model.CheckpointControl, len(controls))
	centers := make([]orb.Point, len(controls))
	boxes := make([][2]*[4]float64, len(controls))
	hash := sha256.New()
	for i, c := range controls {
		lng, lat := c.Center[0], c.Center[1]
		if !checkpointFinite(lng) || !checkpointFinite(lat) || math.Abs(lat) > 90 ||
			!checkpointFinite(c.RadiusM) || c.RadiusM < 1 || c.RadiusM > 5000 {
			return mapPassageCourse{}, fmt.Errorf("%w: invalid map control %d", ErrSegmentValidation, i)
		}
		// World copies, signed zero and the two names for the date line
		// must identify the same course. Longitude is immaterial at a pole.
		// Reducing a decimal world copy can leave a few low bits of
		// noise. Use the same picodegree grid for validation, geometry
		// and identity. The maximum shift is below checkpointMeterEpsilon.
		lng = math.Round(math.Remainder(lng, 360)*1e12) / 1e12
		if lng == 180 {
			lng = -180
		}
		if math.Abs(lat) == 90 {
			lng = 0
		}
		centers[i] = orb.Point{lng + 0, lat + 0}
		// Each timed crossing has a supporting vertex on track_full at
		// most half an edge away. Include the timing tolerances and split
		// the spherical cap at the date line before testing the map path.
		var area searchArea
		area.circleBounds(model.MapPosition(centers[i]), (c.RadiusM+checkpointMaxEdgeM/2+2*checkpointMeterEpsilon)/checkpointEarthRadiusM)
		boxes[i] = area.boxes
		// Require a positive clearance even when round-off puts a tangent
		// just outside the sum of the radii.
		for j, prev := range centers[:i] {
			if checkpointDistanceM(lat, lng, prev[1], prev[0]) <= c.RadiusM+controls[j].RadiusM+checkpointMeterEpsilon {
				return mapPassageCourse{}, fmt.Errorf("%w: map controls %d and %d touch or overlap", ErrSegmentValidation, j, i)
			}
		}
		point, err := geo.MarshalGeoJSON(centers[i])
		if err != nil {
			return mapPassageCourse{}, fmt.Errorf("%w: map control %d: %v", ErrSegmentValidation, i, err)
		}
		fmt.Fprintf(hash, "%x,%x,%x;", centers[i][0], centers[i][1], c.RadiusM)
		forward[i] = model.CheckpointControl{
			Primitive: model.CheckpointControlPoint, GeometryShape: model.CheckpointControlGeometryPoint,
			Geometry: point, HitRadiusM: new(c.RadiusM), Required: true,
		}
	}
	reverse := slices.Clone(forward)
	slices.Reverse(reverse)
	for _, order := range [][]model.CheckpointControl{forward, reverse} {
		for i := range order {
			order[i].SequenceIndex = i
			order[i].Role = model.CheckpointControlCheckpoint
		}
		order[0].Role = model.CheckpointControlStart
		order[len(order)-1].Role = model.CheckpointControlFinish
	}
	return mapPassageCourse{forward: forward, reverse: reverse, boxes: boxes, key: hex.EncodeToString(hash.Sum(nil))}, nil
}

var ErrMapPassageLimit = errors.New("map passage result exceeds memory budget")
var errMapPassageFilter = errors.New("map passages require an edge visibility filter")

// Separate from retained search results. Estimate the live working set
// for one recording, including slice growth, altitude and visibility,
// event replay, hit evidence and passage hashes.
const (
	mapPassageWorkBudget = 64 << 20
	mapPassageFixBytes   = 208
	mapPassageEventBytes = 160
	mapPassageHitBytes   = 640
	mapPassageBytes      = 512
)

// Both directions use the same immutable recording and visibility policy.
func (c mapPassageCourse) measure(ctx context.Context, recording CheckpointRecording, allowEdge func(from, to CheckpointPosition) bool) (forward, reverse []CheckpointPassage, err error) {
	if allowEdge == nil {
		return nil, nil, errMapPassageFilter
	}
	// Only the completed forward passages survive into the reverse sweep.
	// Charge actual crossings, never the product of fixes and controls.
	available := mapPassageWorkBudget - len(recording.points)*mapPassageFixBytes
	perPassage := mapPassageBytes + len(c.forward)*mapPassageHitBytes
	limit := func(events, passages int) error {
		if events*mapPassageEventBytes+passages*perPassage > available {
			return ErrMapPassageLimit
		}
		return nil
	}
	forward, err = measureCheckpointPassages(ctx, recording, c.forward, allowEdge, limit)
	if err != nil {
		return nil, nil, err
	}
	available -= len(forward) * perPassage
	reverse, err = measureCheckpointPassages(ctx, recording, c.reverse, allowEdge, limit)
	if err != nil {
		return nil, nil, err
	}
	return forward, reverse, nil
}

// OccurrenceHash includes the precise boundary events and their supports.
// Scope that evidence to the requested course, direction, owner and recording.
func (c mapPassageCourse) passageID(userID, activityID, direction string, passage CheckpointPassage) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("map-passage:%q:%s:%q:%q:%s", userID, c.key, direction, activityID, passage.OccurrenceHash)))
	return hex.EncodeToString(sum[:])
}

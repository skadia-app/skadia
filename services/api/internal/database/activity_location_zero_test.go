package database

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A recorded point on the equator or the prime meridian has one zero
// coordinate and is a valid position. Only (0, 0) means "no position".
type zeroCoordinateCase struct {
	name               string
	startLat, startLng float64
	endLat, endLng     float64
	wantStart, wantEnd bool
}

var zeroCoordinateCases = []zeroCoordinateCase{
	{name: "equator", startLat: 0, startLng: 10.5, endLat: 0, endLng: 11.25, wantStart: true, wantEnd: true},
	{name: "prime meridian", startLat: 51.5, startLng: 0, endLat: 51.75, endLng: 0, wantStart: true, wantEnd: true},
	{name: "both zero is no position", startLat: 0, startLng: 0, endLat: 0, endLng: 0},
	{name: "end missing only", startLat: 0, startLng: 10.5, endLat: 0, endLng: 0, wantStart: true},
	{name: "regular", startLat: 48.1, startLng: 11.5, endLat: 48.2, endLng: 11.6, wantStart: true, wantEnd: true},
}

func zeroCoordinateData(startedAt time.Time, tc int) *model.ActivityData {
	c := zeroCoordinateCases[tc]
	return &model.ActivityData{
		SportType: "running", StartedAt: startedAt, HasGPS: true,
		StartLat: c.startLat, StartLng: c.startLng, EndLat: c.endLat, EndLng: c.endLng,
	}
}

// assertStoredLocations compares stored endpoints with the expected points.
// ST_X is the longitude, ST_Y the latitude.
func assertStoredLocations(t *testing.T, db *DB, activityID string, want zeroCoordinateCase) {
	t.Helper()
	var startLat, startLng, endLat, endLng *float64
	if err := db.Pool.QueryRow(context.Background(), `
		SELECT ST_Y(start_location), ST_X(start_location), ST_Y(end_location), ST_X(end_location)
		FROM activities WHERE id = $1`, activityID).Scan(&startLat, &startLng, &endLat, &endLng); err != nil {
		t.Fatalf("read locations: %v", err)
	}
	check := func(label string, wantPresent bool, lat, lng *float64, wantLat, wantLng float64) {
		t.Helper()
		if !wantPresent {
			if lat != nil || lng != nil {
				t.Errorf("%s stored as (%v, %v), want NULL", label, lat, lng)
			}
			return
		}
		if lat == nil || lng == nil || *lat != wantLat || *lng != wantLng {
			t.Errorf("%s = (%v, %v), want (%v, %v)", label, lat, lng, wantLat, wantLng)
		}
	}
	check("start_location", want.wantStart, startLat, startLng, want.startLat, want.startLng)
	check("end_location", want.wantEnd, endLat, endLng, want.endLat, want.endLng)
}

func TestInsertActivityKeepsZeroCoordinateLocations(t *testing.T) {
	db, userID, _ := activityEditTestDB(t)
	for i, tc := range zeroCoordinateCases {
		t.Run(tc.name, func(t *testing.T) {
			data := zeroCoordinateData(time.Date(2033, 1, 2, 3, 4, 5+i, 0, time.UTC), i)
			a, err := db.InsertActivity(context.Background(), userID, data)
			if err != nil {
				t.Fatalf("InsertActivity: %v", err)
			}
			assertStoredLocations(t, db, a.ID, tc)
		})
	}
}

func TestInsertActivityWithParentKeepsZeroCoordinateLocations(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()
	parentID := uuid.NewString()
	if err := db.InsertMultisportParent(ctx, &model.Activity{
		ID: parentID, UserID: userID, SportType: "multisport", StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("InsertMultisportParent: %v", err)
	}
	for i, tc := range zeroCoordinateCases {
		t.Run(tc.name, func(t *testing.T) {
			data := zeroCoordinateData(time.Date(2033, 2, 2, 3, 4, 5+i, 0, time.UTC), i)
			a, err := db.InsertActivityWithParent(ctx, userID, data, parentID)
			if err != nil {
				t.Fatalf("InsertActivityWithParent: %v", err)
			}
			assertStoredLocations(t, db, a.ID, tc)
		})
	}
}

func TestUpdateActivityParserMetricsKeepsZeroCoordinateLocations(t *testing.T) {
	db, _, activityID := activityEditTestDB(t)
	for i, tc := range zeroCoordinateCases {
		t.Run(tc.name, func(t *testing.T) {
			data := zeroCoordinateData(time.Date(2033, 3, 2, 3, 4, 5+i, 0, time.UTC), i)
			if err := db.UpdateActivityParserMetrics(context.Background(), activityID, data); err != nil {
				t.Fatalf("UpdateActivityParserMetrics: %v", err)
			}
			assertStoredLocations(t, db, activityID, tc)
		})
	}
}

// Attachment validation observes the same NULL assignments as replay.
// This also verifies that a point on one coordinate axis cannot be mistaken
// for a missing position, even when the file has no GPS stream.
func TestParserMetricsProjectionReportsMissingEndpoints(t *testing.T) {
	for i, tc := range zeroCoordinateCases {
		t.Run(tc.name, func(t *testing.T) {
			data := zeroCoordinateData(time.Date(2033, 3, 2, 3, 4, 5, 0, time.UTC), i)
			data.HasGPS = false
			nulls, _ := parserMetricProjection(data, parserMetricsOptions{}, nil)
			if slices.Contains(nulls, "start_location") == tc.wantStart || slices.Contains(nulls, "end_location") == tc.wantEnd {
				t.Errorf("unexpected endpoint NULL assignments: %v", nulls)
			}
		})
	}
}

package handler

import (
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// smeSegment inserts a segment following the synthetic walk between the two
// stream offsets (seconds) and rebuilds its eligibility projection.
func (e *wtEnv) smeSegment(fromS, toS int) string {
	e.t.Helper()
	pts := wtPoints()
	wkt := "LINESTRING("
	for s := fromS; s <= toS; s += 60 {
		if s > fromS {
			wkt += ","
		}
		wkt += fmtLngLat(*pts[s].Lng, *pts[s].Lat)
	}
	wkt += ")"
	segID := uuid.New().String()
	if _, err := e.pool.Exec(e.ctx, `
		INSERT INTO segments (id, created_by, name, sport_group, segment_type)
		VALUES ($1, $2, 'effective-speed-test', 'bike', 'standard')`, segID, e.user); err != nil {
		e.t.Fatalf("insert segment: %v", err)
	}
	if _, err := e.pool.Exec(e.ctx, `
		INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from)
		VALUES ($1, $2, 1, ST_GeomFromText($3, 4326), '2000-01-01')`, uuid.New().String(), segID, wkt); err != nil {
		e.t.Fatalf("insert segment version: %v", err)
	}
	if err := e.db.RebuildSegmentCourseEligibilityProjection(e.ctx, segID); err != nil {
		e.t.Fatalf("rebuild eligibility: %v", err)
	}
	return segID
}

func fmtLngLat(lng, lat float64) string {
	return trimFloat(lng) + " " + trimFloat(lat)
}

func trimFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', 7, 64)
}

// effortAvgSpeed matches the activity against the segment and returns the
// stored average speed and the effort window.
func (e *wtEnv) smeMatch(id, segID string) (avg *float64, start time.Time, elapsedS float64) {
	e.t.Helper()
	if err := e.db.EnsureActivityTrack(e.ctx, id); err != nil {
		e.t.Fatalf("EnsureActivityTrack: %v", err)
	}
	if err := MatchActivitySegments(e.ctx, e.db, id, e.user, "cycling", "", nil, wtStart); err != nil {
		e.t.Fatalf("match segments: %v", err)
	}
	if err := e.pool.QueryRow(e.ctx, `
		SELECT avg_speed_ms, started_at, elapsed_time_s FROM segment_efforts
		WHERE segment_id = $1 AND activity_id = $2 AND superseded_at IS NULL`, segID, id).Scan(&avg, &start, &elapsedS); err != nil {
		e.t.Fatalf("read effort: %v", err)
	}
	return avg, start, elapsedS
}

// A derived activity's effort averages the effective speed over the
// traversal; a file activity keeps the device speed. Geometry and elapsed
// time are unchanged.
func TestMatchActivitySegments_EffectiveSpeed(t *testing.T) {
	e := newWTEnv(t)
	derived := e.activity()
	file := e.activity()
	// The device speed channel is wrong for both (5 m/s on a 1.3 m/s walk).
	for _, id := range []string{derived, file} {
		if _, err := e.pool.Exec(e.ctx, `UPDATE activity_streams SET speed_ms = 5 WHERE activity_id = $1`, id); err != nil {
			t.Fatalf("set device speed: %v", err)
		}
	}
	e.apply(derived, database.TotalsOptions{UserDecision: &database.UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS}})

	segID := e.smeSegment(600, 1800)

	gotFile, _, _ := e.smeMatch(file, segID)
	if gotFile == nil || math.Abs(*gotFile-5) > 1e-4 {
		t.Fatalf("file activity avg speed = %v, want device speed 5", gotFile)
	}

	got, start, elapsed := e.smeMatch(derived, segID)
	if got == nil {
		t.Fatal("derived effort has no average speed")
	}
	stream, meta, err := e.db.GetEffectiveGPSStream(e.ctx, derived)
	if err != nil {
		t.Fatalf("GetEffectiveGPSStream: %v", err)
	}
	if !meta.Sources.Derives() {
		t.Fatal("derived activity does not derive effective values")
	}
	end := start.Add(time.Duration(elapsed * float64(time.Second)))
	var sum float64
	var n int
	for _, p := range stream {
		if p.SpeedMs != nil && !p.Time.Before(start) && !p.Time.After(end) {
			sum += *p.SpeedMs
			n++
		}
	}
	if n == 0 {
		t.Fatal("no stream points in the effort window")
	}
	want := sum / float64(n)
	if math.Abs(*got-want) > 0.05 {
		t.Fatalf("derived avg speed = %.3f, want mean of effective speeds %.3f", *got, want)
	}
	if math.Abs(*got-1.3) > 0.2 {
		t.Fatalf("derived avg speed = %.3f, want about the walking speed 1.3 (device speed is 5)", *got)
	}
}

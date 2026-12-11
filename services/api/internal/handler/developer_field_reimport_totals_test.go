package handler

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const reimportTotalsSeconds = 3600

// reimportGPSActivity stores a straight 1 Hz walk north at 1.3 m/s with
// developer fields on every row. With duplicate, the row at second 100 is
// stored twice (an exact copy), which the write-back consolidates.
func (f reimportFixture) reimportGPSActivity(t *testing.T, duplicate bool) string {
	t.Helper()
	ctx := context.Background()
	records := make([]fitRecord, reimportTotalsSeconds+1)
	for i := range records {
		records[i] = fitRecord{1: proto.Uint16(3302)}
	}
	fileID := f.fs.store(t, f.pool, f.userID, f.fitFile(t, records, 0))
	id := ""
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s,
		                        file_id, original_file_format, original_filename, created_at)
		VALUES ($1, 'hiking', $2, $3, $4, $5, 'fit', 'synthetic.fit', $6)
		RETURNING id`,
		f.userID, f.base, f.base.Add(reimportTotalsSeconds*time.Second), reimportTotalsSeconds,
		fileID, f.created).Scan(&id); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	const insertSQL = `
		INSERT INTO activity_streams (activity_id, time, lat, lng, altitude_m, heart_rate, developer_fields)
		SELECT $1, $2::timestamptz + s * interval '1 second',
		       48.0 + 1.3 * s / $3::float8, 11.0, 800, 141, $4::jsonb
		FROM generate_series($5::int, $6::int) AS s`
	last := reimportTotalsSeconds
	if _, err := f.pool.Exec(ctx, insertSQL, id, f.base, geo.MetersPerDegreeLat, f.tempJSON("3302"), 0, last); err != nil {
		t.Fatalf("insert stream rows: %v", err)
	}
	if duplicate {
		if _, err := f.pool.Exec(ctx, insertSQL, id, f.base, geo.MetersPerDegreeLat, f.tempJSON("3302"), 100, 100); err != nil {
			t.Fatalf("insert duplicate row: %v", err)
		}
	}
	return id
}

// appliedDistance returns the applied distance of the decision row.
func (f reimportFixture) appliedDistance(t *testing.T, id string) (source string, applied float64) {
	t.Helper()
	if err := f.pool.QueryRow(context.Background(), `
		SELECT source, applied_value FROM activity_value_decisions
		WHERE activity_id = $1 AND metric = 'distance'`, id).Scan(&source, &applied); err != nil {
		t.Fatalf("read distance decision: %v", err)
	}
	return source, applied
}

// TestRunDeveloperFieldReimport_ReevaluatesConsolidatedStream: a rewrite that
// consolidates rows may change the check input, so the pass re-evaluates the
// stored decision; a rewrite without consolidation changes no check input and
// leaves a (here deliberately stale) decision alone. Requires
// TEST_DATABASE_URL to be set.
func TestRunDeveloperFieldReimport_ReevaluatesConsolidatedStream(t *testing.T) {
	f := newReimportFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO user_enrichment_settings (user_id, enable_value_auto_correction) VALUES ($1, true)
		ON CONFLICT (user_id) DO UPDATE SET enable_value_auto_correction = true`, f.userID); err != nil {
		t.Fatalf("enable auto correction: %v", err)
	}
	_, filter := f.runFixture(t)

	trueDistance := 1.3 * reimportTotalsSeconds
	// makeDecided stores the activity and a decision with an under-counted
	// file distance (auto gps), then makes the applied value stale.
	makeDecided := func(duplicate bool) (id string, fresh float64) {
		id = f.reimportGPSActivity(t, duplicate)
		half := trueDistance * 0.5
		moving := float64(reimportTotalsSeconds)
		zero := 0.0
		if _, err := f.h.DB.ApplyActivityTotals(ctx, id, database.TotalsOptions{File: &database.FileTotals{
			DistanceM: &half, ElevationGainM: &zero, ElevationLossM: &zero, MovingTimeS: &moving,
			Origins: model.TotalsOrigins{Distance: model.OriginDeviceSession, Elevation: model.OriginDeviceSession, MovingTime: model.OriginDeviceSession},
		}}); err != nil {
			t.Fatalf("apply totals: %v", err)
		}
		src, applied := f.appliedDistance(t, id)
		if src != "gps" || math.Abs(applied-trueDistance) > 0.02*trueDistance {
			t.Fatalf("decision %s applied %.1f, want gps near %.1f", src, applied, trueDistance)
		}
		if _, err := f.pool.Exec(ctx, `UPDATE activity_value_decisions SET applied_value = applied_value + 50
			WHERE activity_id = $1 AND metric = 'distance'`, id); err != nil {
			t.Fatalf("make stale: %v", err)
		}
		return id, applied
	}
	consolidated, consolidatedFresh := makeDecided(true)
	clean, cleanFresh := makeDecided(false)

	if err := f.h.runDeveloperFieldReimport(ctx, filter); err != nil {
		t.Fatalf("pass: %v", err)
	}
	for _, id := range []string{consolidated, clean} {
		if rows := f.rows(t, id); len(rows) == 0 || rows[0].Format != "1" {
			t.Fatalf("activity %s not rewritten: %+v", id, rows)
		}
	}

	src, applied := f.appliedDistance(t, consolidated)
	if src != "gps" || math.Abs(applied-consolidatedFresh) > 1e-6 {
		t.Errorf("consolidated: decision %s applied %.3f, want the re-evaluated gps %.3f", src, applied, consolidatedFresh)
	}
	if _, applied := f.appliedDistance(t, clean); math.Abs(applied-(cleanFresh+50)) > 1e-6 {
		t.Errorf("clean: applied %.3f, want the untouched stale %.3f (no check input changed)", applied, cleanFresh+50)
	}
}

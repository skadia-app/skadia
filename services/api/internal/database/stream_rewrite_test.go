package database

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Synthetic position far from any real data, inside the test raster below.
const (
	rewriteTestLat = -47.6
	rewriteTestLng = -132.4
)

// fullStreamPoint returns a stream point with every field of model.StreamPoint
// set to a distinct non-zero value, derived from the struct via reflection.
// A field type it cannot fill fails the test, so new StreamPoint fields are
// covered automatically. Values are exactly representable in REAL columns and,
// for up to 300 seeds, fit into SMALLINT ones.
func fullStreamPoint(t *testing.T, at time.Time, seed int) model.StreamPoint {
	t.Helper()
	var p model.StreamPoint
	v := reflect.ValueOf(&p).Elem()
	for i := range v.NumField() {
		f := v.Field(i)
		name := v.Type().Field(i).Name
		n := seed*v.NumField() + i + 1
		switch f.Interface().(type) {
		case time.Time:
			f.Set(reflect.ValueOf(at))
		case *float64:
			x := float64(n) + 0.5
			f.Set(reflect.ValueOf(&x))
		case *float32:
			x := float32(n) + 0.25
			f.Set(reflect.ValueOf(&x))
		case *int16:
			x := int16(n)
			f.Set(reflect.ValueOf(&x))
		case *int32:
			x := int32(n)
			f.Set(reflect.ValueOf(&x))
		case bool:
			f.SetBool(true)
		case int:
			f.SetInt(1) // a format version the storage keeps
		case map[string]any:
			f.Set(reflect.ValueOf(map[string]any{
				"synthetic_field": float64(n) + 0.5,
				"synthetic_list":  []any{float64(1), float64(n)},
			}))
		default:
			t.Fatalf("fullStreamPoint: unsupported StreamPoint field %s of type %s", name, f.Type())
		}
		if f.IsZero() {
			t.Fatalf("fullStreamPoint: field %s left unset", name)
		}
	}
	lat, lng := rewriteTestLat+float64(seed)*0.0001, rewriteTestLng+float64(seed)*0.0001
	p.Lat, p.Lng = &lat, &lng
	return p
}

func insertRewriteTestActivity(t *testing.T, ctx context.Context, pool *pgxpool.Pool, startedAt time.Time) string {
	t.Helper()
	var userID string
	username := "stream-rewrite-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test')
		RETURNING id`, username, username+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	var activityID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'running', $2)
		RETURNING id`, userID, startedAt).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return activityID
}

func assertStreamsEqual(t *testing.T, stage string, got, want []model.StreamPoint) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d points, want %d", stage, len(got), len(want))
	}
	for i := range want {
		g, w := reflect.ValueOf(got[i]), reflect.ValueOf(want[i])
		for f := range w.NumField() {
			name := w.Type().Field(f).Name
			gv, wv := g.Field(f).Interface(), w.Field(f).Interface()
			if gt, ok := gv.(time.Time); ok {
				if !gt.Equal(wv.(time.Time)) {
					t.Errorf("%s: point %d %s = %v, want %v", stage, i, name, gt, wv)
				}
				continue
			}
			if !reflect.DeepEqual(gv, wv) {
				t.Errorf("%s: point %d field %s not preserved: got %s, want %s",
					stage, i, name, describe(g.Field(f)), describe(w.Field(f)))
			}
		}
	}
}

func describe(v reflect.Value) string {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return "nil"
		}
		return fmt.Sprintf("%v", v.Elem().Interface())
	}
	return fmt.Sprintf("%#v", v.Interface())
}

// TestReplaceStreams_PreservesAllColumns verifies that every StreamPoint field
// written by InsertStreams is read back by GetStreamPoints and survives a
// ReplaceStreams rewrite, which is how DEM elevation correction rewrites
// streams. Requires TEST_DATABASE_URL to be set.
func TestReplaceStreams_PreservesAllColumns(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	start := time.Date(2026, 4, 3, 6, 0, 0, 0, time.UTC)
	activityID := insertRewriteTestActivity(t, ctx, pool, start)
	want := []model.StreamPoint{
		fullStreamPoint(t, start, 1),
		fullStreamPoint(t, start.Add(time.Second), 2),
	}
	if err := db.InsertStreams(ctx, activityID, want); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}

	read, err := db.GetStreamPoints(ctx, activityID)
	if err != nil {
		t.Fatalf("GetStreamPoints: %v", err)
	}
	assertStreamsEqual(t, "after insert", read, want)

	if err := db.ReplaceStreams(ctx, activityID, read); err != nil {
		t.Fatalf("ReplaceStreams: %v", err)
	}
	reread, err := db.GetStreamPoints(ctx, activityID)
	if err != nil {
		t.Fatalf("GetStreamPoints after replace: %v", err)
	}
	assertStreamsEqual(t, "after replace", reread, want)
}

// TestReplaceStreams_FailureKeepsStoredStream verifies that a failing insert
// rolls back the delete. Requires TEST_DATABASE_URL to be set.
func TestReplaceStreams_FailureKeepsStoredStream(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	start := time.Date(2026, 4, 3, 8, 0, 0, 0, time.UTC)
	activityID := insertRewriteTestActivity(t, ctx, pool, start)
	stored := []model.StreamPoint{fullStreamPoint(t, start, 3)}
	if err := db.InsertStreams(ctx, activityID, stored); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}

	// NaN cannot be encoded as JSON, so the insert fails after the delete.
	broken := []model.StreamPoint{{Time: start, DeveloperFields: map[string]any{"x": math.NaN()}}}
	if err := db.ReplaceStreams(ctx, activityID, broken); err == nil {
		t.Fatal("ReplaceStreams with an unencodable point succeeded, want error")
	}

	read, err := db.GetStreamPoints(ctx, activityID)
	if err != nil {
		t.Fatalf("GetStreamPoints: %v", err)
	}
	assertStreamsEqual(t, "after failed replace", read, stored)
}

// correctStreamsFromDEM runs the stream part of the DEM rewrite
// (ApplyDEMElevation: read, applyDEMCorrection, ReplaceStreamsTx) under the
// activity's stream lock. The two-point streams of these tests are too
// short for the value check, so the elevation decision (covered by
// dem_apply_test.go) is not set here.
func correctStreamsFromDEM(ctx context.Context, db *DB, activityID string) (corrected int, source string, err error) {
	err = db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		streams, err := db.GetStreamPointsTx(ctx, tx, activityID)
		if err != nil {
			return err
		}
		stats, err := applyDEMCorrection(ctx, tx, streams, selectedDEMPolicy)
		if err != nil {
			return err
		}
		corrected, source = stats.Corrected, stats.Source
		return db.ReplaceStreamsTx(ctx, tx, activityID, streams)
	})
	return corrected, source, err
}

// TestDEMRewrite_PreservesStreamColumns runs the DEM rewrite against a
// synthetic raster tile and verifies that only altitude changes. Requires
// TEST_DATABASE_URL to be set.
func TestDEMRewrite_PreservesStreamColumns(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	const demElevation = 512.25 // exact in a 32-bit float band
	source := "lidar_test_" + uuid.NewString()[:8]
	var rid int
	if err := pool.QueryRow(ctx, `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, ST_AddBand(
			ST_MakeEmptyRaster(20, 20, $2::float8, $3::float8, 0.001, -0.001, 0, 0, 4326),
			'32BF'::text, $4::float8, NULL))
		RETURNING rid`,
		source, rewriteTestLng-0.005, rewriteTestLat+0.005, demElevation).Scan(&rid); err != nil {
		t.Fatalf("insert synthetic raster tile: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
	})

	start := time.Date(2026, 4, 3, 10, 0, 0, 0, time.UTC)
	activityID := insertRewriteTestActivity(t, ctx, pool, start)
	original := []model.StreamPoint{
		fullStreamPoint(t, start, 4),
		fullStreamPoint(t, start.Add(time.Second), 5),
	}
	for i := range original {
		alt := demElevation - 10 // within the correction threshold
		original[i].AltitudeM = &alt
	}
	if err := db.InsertStreams(ctx, activityID, original); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}

	corrected, gotSource, err := correctStreamsFromDEM(ctx, db, activityID)
	if err != nil {
		t.Fatalf("correctStreamsFromDEM: %v", err)
	}
	if corrected != len(original) || gotSource != source {
		t.Fatalf("corrected = %d (source %q), want %d (source %q)", corrected, gotSource, len(original), source)
	}

	want := make([]model.StreamPoint, len(original))
	copy(want, original)
	for i := range want {
		alt := demElevation
		want[i].AltitudeM = &alt
	}
	read, err := db.GetStreamPoints(ctx, activityID)
	if err != nil {
		t.Fatalf("GetStreamPoints: %v", err)
	}
	assertStreamsEqual(t, "after DEM correction", read, want)
}

func countStreamRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool, activityID string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_streams WHERE activity_id = $1`, activityID).Scan(&n); err != nil {
		t.Fatalf("count stream rows: %v", err)
	}
	return n
}

// TestReplaceStreams_ConcurrentRewritesDoNotDuplicate verifies that parallel
// rewrites of the same activity are serialized: without the stream lock both
// deletes run before either insert commits and the rows end up twice.
// Requires TEST_DATABASE_URL to be set.
func TestReplaceStreams_ConcurrentRewritesDoNotDuplicate(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	start := time.Date(2026, 4, 3, 12, 0, 0, 0, time.UTC)
	activityID := insertRewriteTestActivity(t, ctx, pool, start)
	points := make([]model.StreamPoint, 200)
	for i := range points {
		points[i] = fullStreamPoint(t, start.Add(time.Duration(i)*time.Second), i)
	}
	if err := db.InsertStreams(ctx, activityID, points); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}

	for round := range 5 {
		errs := make(chan error, 4)
		for range 4 {
			go func() { errs <- db.ReplaceStreams(ctx, activityID, points) }()
		}
		for range 4 {
			if err := <-errs; err != nil {
				t.Fatalf("round %d: ReplaceStreams: %v", round, err)
			}
		}
		if n := countStreamRows(t, ctx, pool, activityID); n != len(points) {
			t.Fatalf("round %d: %d stream rows after concurrent rewrites, want %d", round, n, len(points))
		}
	}
}

// TestRewriteStreams_ConcurrentWriterIsNotLost verifies that a locked stream
// writer starting while a rewrite holds the stream waits for it and applies
// its change afterwards instead of being overwritten.
// Requires TEST_DATABASE_URL to be set.
func TestRewriteStreams_ConcurrentWriterIsNotLost(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	start := time.Date(2026, 4, 3, 14, 0, 0, 0, time.UTC)
	activityID := insertRewriteTestActivity(t, ctx, pool, start)
	points := []model.StreamPoint{
		fullStreamPoint(t, start, 6),
		fullStreamPoint(t, start.Add(time.Second), 7),
	}
	if err := db.InsertStreams(ctx, activityID, points); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}

	const newSpeed, newAltitude = 9.5, 777.5
	speedDone := make(chan error, 1)
	err := db.RewriteStreams(ctx, activityID, func(_ pgx.Tx, streams []model.StreamPoint) (bool, error) {
		speeds := make([]model.StreamPoint, len(streams))
		for i := range streams {
			v := newSpeed
			speeds[i] = model.StreamPoint{Time: streams[i].Time, SpeedMS: &v}
		}
		go func() { speedDone <- db.UpdateStreamSpeeds(ctx, activityID, speeds) }()
		select {
		case err := <-speedDone:
			return false, fmt.Errorf("speed update finished while the rewrite held the stream (err=%v)", err)
		case <-time.After(300 * time.Millisecond):
		}
		for i := range streams {
			v := newAltitude
			streams[i].AltitudeM = &v
		}
		return true, nil
	})
	if err != nil {
		t.Fatalf("RewriteStreams: %v", err)
	}
	select {
	case err := <-speedDone:
		if err != nil {
			t.Fatalf("UpdateStreamSpeeds: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("speed update did not finish after the rewrite")
	}

	read, err := db.GetStreamPoints(ctx, activityID)
	if err != nil {
		t.Fatalf("GetStreamPoints: %v", err)
	}
	if len(read) != len(points) {
		t.Fatalf("%d points, want %d", len(read), len(points))
	}
	for i, p := range read {
		if p.AltitudeM == nil || *p.AltitudeM != newAltitude {
			t.Errorf("point %d altitude = %v, want %v", i, p.AltitudeM, newAltitude)
		}
		if p.SpeedMS == nil || *p.SpeedMS != newSpeed {
			t.Errorf("point %d speed = %v, want %v (concurrent update lost)", i, p.SpeedMS, newSpeed)
		}
	}
}

// TestReplaceStreams_EmptyInput verifies that an empty replacement never
// deletes a stored stream. Requires TEST_DATABASE_URL to be set.
func TestReplaceStreams_EmptyInput(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	start := time.Date(2026, 4, 3, 16, 0, 0, 0, time.UTC)
	empty := insertRewriteTestActivity(t, ctx, pool, start)
	if err := db.ReplaceStreams(ctx, empty, nil); err != nil {
		t.Fatalf("ReplaceStreams on an activity without stream: %v", err)
	}

	stored := insertRewriteTestActivity(t, ctx, pool, start)
	points := []model.StreamPoint{fullStreamPoint(t, start, 8)}
	if err := db.InsertStreams(ctx, stored, points); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}
	if err := db.ReplaceStreams(ctx, stored, nil); !errors.Is(err, ErrEmptyStreamReplacement) {
		t.Fatalf("ReplaceStreams with empty input = %v, want ErrEmptyStreamReplacement", err)
	}
	if n := countStreamRows(t, ctx, pool, stored); n != len(points) {
		t.Fatalf("%d stream rows after refused replacement, want %d", n, len(points))
	}
}

// TestReplaceStreamsTx_ForcesCustomPlansKeepsDecompressionLimit verifies that
// ReplaceStreamsTx forces custom plans inside the transaction, so its delete
// removes the activity's compressed batches directly, and leaves
// timescaledb.max_tuples_decompressed_per_dml_transaction at its configured
// value as a guard against runaway decompression.
func TestReplaceStreamsTx_ForcesCustomPlansKeepsDecompressionLimit(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	start := time.Date(2026, 4, 3, 17, 0, 0, 0, time.UTC)
	activityID := insertRewriteTestActivity(t, ctx, pool, start)
	pts := []model.StreamPoint{fullStreamPoint(t, start, 10)}
	if err := db.InsertStreams(ctx, activityID, pts); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}

	var configuredLimit string
	if err := pool.QueryRow(ctx, `SHOW timescaledb.max_tuples_decompressed_per_dml_transaction`).Scan(&configuredLimit); err != nil {
		t.Fatalf("show configured limit: %v", err)
	}

	var insideLimit, insidePlanMode string
	err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		if err := db.ReplaceStreamsTx(ctx, tx, activityID, pts); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SHOW plan_cache_mode`).Scan(&insidePlanMode); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SHOW timescaledb.max_tuples_decompressed_per_dml_transaction`).Scan(&insideLimit)
	})
	if err != nil {
		t.Fatalf("WithActivityStreamsLock: %v", err)
	}
	if insidePlanMode != "force_custom_plan" {
		t.Fatalf("plan_cache_mode inside tx = %q, want \"force_custom_plan\"", insidePlanMode)
	}
	if insideLimit != configuredLimit {
		t.Fatalf("timescaledb.max_tuples_decompressed_per_dml_transaction inside tx = %q, want configured %q", insideLimit, configuredLimit)
	}
}

// TestCopyStreams_ConsolidatesLosslessAndPreservesConflicts verifies that
// copyStreams normalizes exact duplicates and complementary NULL/non-NULL
// splits while leaving genuine non-nil timestamp conflicts untouched.
func TestCopyStreams_ConsolidatesLosslessAndPreservesConflicts(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	start := time.Date(2026, 4, 3, 18, 0, 0, 0, time.UTC)
	activityID := insertRewriteTestActivity(t, ctx, pool, start)

	lat, lng := rewriteTestLat, rewriteTestLng
	hr1, hr2 := int16(140), int16(165)
	pw := int16(250)

	in := []model.StreamPoint{
		// t+0s: lossless complementary split (GPS + HR) + exact dup of HR
		{Time: start, Lat: &lat, Lng: &lng},
		{Time: start, HeartRate: &hr1},
		{Time: start, HeartRate: &hr1},
		// t+1s: genuine non-nil HR conflict -> MUST be preserved as 2 rows
		{Time: start.Add(time.Second), HeartRate: &hr1, PowerW: &pw},
		{Time: start.Add(time.Second), HeartRate: &hr2, PowerW: &pw},
	}

	if err := db.InsertStreams(ctx, activityID, in); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}

	got, err := db.GetStreamPoints(ctx, activityID)
	if err != nil {
		t.Fatalf("GetStreamPoints: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("stored rows = %d, want 3 (1 lossless merged + 2 conflicting)", len(got))
	}
	if got[0].Lat == nil || *got[0].Lat != lat || got[0].HeartRate == nil || *got[0].HeartRate != hr1 {
		t.Fatalf("t+0s lossless merge unexpected: %+v", got[0])
	}
	hrs := []int16{*got[1].HeartRate, *got[2].HeartRate}
	if (hrs[0] != hr1 || hrs[1] != hr2) && (hrs[0] != hr2 || hrs[1] != hr1) {
		t.Fatalf("t+1s conflicting rows not preserved: got HR=%v, want {%d, %d}", hrs, hr1, hr2)
	}
}

// TestDEMRewriteStreams_PreservesTimestampConflict confirms that a DEM
// elevation rewrite via RewriteStreams on an activity containing two
// conflicting HR rows at the same timestamp updates elevation while keeping
// both conflicting rows intact (never silently discarding either row).
func TestDEMRewriteStreams_PreservesTimestampConflict(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	const demElevation = 610.5
	source := "lidar_conflict_" + uuid.NewString()[:8]
	var rid int
	if err := pool.QueryRow(ctx, `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, ST_AddBand(
			ST_MakeEmptyRaster(20, 20, $2::float8, $3::float8, 0.001, -0.001, 0, 0, 4326),
			'32BF'::text, $4::float8, NULL))
		RETURNING rid`,
		source, rewriteTestLng-0.005, rewriteTestLat+0.005, demElevation).Scan(&rid); err != nil {
		t.Fatalf("insert synthetic raster tile: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
	})

	start := time.Date(2026, 4, 3, 19, 0, 0, 0, time.UTC)
	activityID := insertRewriteTestActivity(t, ctx, pool, start)

	lat, lng := rewriteTestLat, rewriteTestLng
	alt1, alt2 := demElevation-8, demElevation-8
	hr1, hr2 := int16(135), int16(172)
	in := []model.StreamPoint{
		{Time: start, Lat: &lat, Lng: &lng, AltitudeM: &alt1, HeartRate: &hr1},
		{Time: start, Lat: &lat, Lng: &lng, AltitudeM: &alt2, HeartRate: &hr2},
	}
	if err := db.InsertStreams(ctx, activityID, in); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}

	corrected, _, err := correctStreamsFromDEM(ctx, db, activityID)
	if err != nil {
		t.Fatalf("correctStreamsFromDEM: %v", err)
	}
	if corrected != 2 {
		t.Fatalf("corrected = %d, want 2", corrected)
	}

	got, err := db.GetStreamPoints(ctx, activityID)
	if err != nil {
		t.Fatalf("GetStreamPoints: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("DEM rewrite collapsed conflicting rows: got %d rows, want 2", len(got))
	}
	for i, p := range got {
		if p.AltitudeM == nil || *p.AltitudeM != demElevation {
			t.Errorf("row %d altitude = %v, want %v", i, p.AltitudeM, demElevation)
		}
	}
	hrs := []int16{*got[0].HeartRate, *got[1].HeartRate}
	if (hrs[0] != hr1 || hrs[1] != hr2) && (hrs[0] != hr2 || hrs[1] != hr1) {
		t.Fatalf("DEM rewrite lost HR conflict: got %v, want {%d, %d}", hrs, hr1, hr2)
	}
}

// TestAcquireActivityPostProcessLock_SerializesAndAllowsInnerStreamLock
// verifies the global lock ordering invariant: activity_postprocess:<id>
// serializes concurrent callers while permitting the holder to acquire the
// inner activity_streams:<id> lock cleanly.
func TestAcquireActivityPostProcessLock_SerializesAndAllowsInnerStreamLock(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	activityID := uuid.NewString()
	unlock1, err := db.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		t.Fatalf("AcquireActivityPostProcessLock #1: %v", err)
	}

	// Inner stream lock MUST succeed while holding the outer PostProcess lock.
	if err := db.WithActivityStreamsLock(ctx, activityID, func(_ pgx.Tx) error {
		return nil
	}); err != nil {
		unlock1()
		t.Fatalf("inner WithActivityStreamsLock while holding PostProcess lock failed: %v", err)
	}

	acquired2 := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		unlock2, err := db.AcquireActivityPostProcessLock(ctx, activityID)
		if err != nil {
			errCh <- err
			return
		}
		close(acquired2)
		unlock2()
		errCh <- nil
	}()

	select {
	case <-acquired2:
		unlock1()
		t.Fatal("second caller acquired PostProcess lock while first still held it")
	case <-time.After(150 * time.Millisecond):
	}

	// Calling unlock twice must be idempotent.
	unlock1()
	unlock1()

	select {
	case <-acquired2:
	case <-time.After(5 * time.Second):
		t.Fatal("second caller did not acquire PostProcess lock after first unlocked")
	}
	if err := <-errCh; err != nil {
		t.Fatalf("second caller error: %v", err)
	}
}

// TestWithActivityStreamsLock_NonReentrancy verifies that re-entering
// WithActivityStreamsLock on the same activityID from inside the callback
// blocks on the advisory lock (and fails cleanly when the inner context times
// out), confirming why callers must never call pool-tx locking helpers inside
// the callback.
func TestWithActivityStreamsLock_NonReentrancy(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	activityID := uuid.NewString()
	err := db.WithActivityStreamsLock(ctx, activityID, func(_ pgx.Tx) error {
		innerCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
		defer cancel()
		innerErr := db.WithActivityStreamsLock(innerCtx, activityID, func(_ pgx.Tx) error {
			return nil
		})
		if innerErr == nil {
			t.Fatal("re-entrant WithActivityStreamsLock unexpectedly succeeded")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("outer WithActivityStreamsLock: %v", err)
	}
}

// TestBestEffortLock_ExplicitUnlockAcrossConnections verifies that releasing a
// session-scoped best-effort advisory lock explicitly calls pg_advisory_unlock
// so a subsequent TryAcquireBestEffortLock on a DIFFERENT pooled connection
// succeeds instead of being permanently blocked by an unreleased session lock.
func TestBestEffortLock_ExplicitUnlockAcrossConnections(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	userID := uuid.NewString()

	unlock1, ok, err := db.TryAcquireBestEffortLock(ctx, userID)
	if err != nil || !ok {
		t.Fatalf("first TryAcquireBestEffortLock = (%v, %v), want (true, nil)", ok, err)
	}
	// While lock1 is held, a second concurrent acquisition must report false.
	_, ok2, err := db.TryAcquireBestEffortLock(ctx, userID)
	if err != nil || ok2 {
		t.Fatalf("concurrent TryAcquireBestEffortLock while held = (%v, %v), want (false, nil)", ok2, err)
	}
	// Release lock1 and hold a busy connection so the pool hands out a different
	// connection for the next acquisition.
	unlock1()
	unlock1() // idempotent

	busyConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire busyConn: %v", err)
	}
	defer busyConn.Release()

	unlock3, ok3, err := db.TryAcquireBestEffortLock(ctx, userID)
	if err != nil || !ok3 {
		t.Fatalf("post-unlock TryAcquireBestEffortLock = (%v, %v), want (true, nil)", ok3, err)
	}
	unlock3()
}

// TestAcquireActivityPostProcessLock_WaiterDoesNotPinPoolConn verifies that a
// caller waiting on a cross-replica PG session advisory lock releases its
// pooled connection between retries so concurrent waiters cannot starve db.Pool.
func TestAcquireActivityPostProcessLock_WaiterDoesNotPinPoolConn(t *testing.T) {
	ctx := context.Background()
	dsn := testdb.RequireSafeDSN(t)
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	// Tiny pool (MaxConns=2): if 2 waiters pinned connections while blocked,
	// any helper query on db.Pool would deadlock immediately.
	poolCfg.MaxConns = 2
	smallPool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig: %v", err)
	}
	t.Cleanup(smallPool.Close)
	db := &DB{Pool: smallPool}

	// Simulate another replica holding the PostgreSQL session advisory lock on a
	// dedicated non-pooled connection.
	otherReplicaConn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("pgx.Connect: %v", err)
	}
	defer otherReplicaConn.Close(context.Background())

	activityID := uuid.NewString()
	if _, err := otherReplicaConn.Exec(ctx,
		`SELECT pg_advisory_lock(hashtextextended('activity_postprocess:' || $1, 0))`,
		activityID,
	); err != nil {
		t.Fatalf("other replica lock: %v", err)
	}
	unlocked := false
	defer func() {
		if !unlocked {
			_, _ = otherReplicaConn.Exec(context.Background(),
				`SELECT pg_advisory_unlock(hashtextextended('activity_postprocess:' || $1, 0))`,
				activityID)
		}
	}()

	waiterDone := make(chan error, 1)
	go func() {
		unlock, err := db.AcquireActivityPostProcessLock(ctx, activityID)
		if err != nil {
			waiterDone <- err
			return
		}
		unlock()
		waiterDone <- nil
	}()

	// Give the waiter time to hit !acquired and enter backoff; meanwhile db.Pool
	// must still serve queries freely on both of its slots without starvation.
	time.Sleep(60 * time.Millisecond)
	select {
	case err := <-waiterDone:
		t.Fatalf("waiter acquired lock prematurely while other replica held it: %v", err)
	default:
	}
	var one int
	if err := smallPool.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		t.Fatalf("smallPool starved while waiter was blocked: %v", err)
	}

	if _, err := otherReplicaConn.Exec(ctx,
		`SELECT pg_advisory_unlock(hashtextextended('activity_postprocess:' || $1, 0))`,
		activityID,
	); err != nil {
		t.Fatalf("other replica unlock: %v", err)
	}
	unlocked = true

	select {
	case err := <-waiterDone:
		if err != nil {
			t.Fatalf("waiter failed after other replica released lock: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not acquire lock after other replica released it")
	}
}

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
// covered automatically. Values are exactly representable in REAL columns.
func fullStreamPoint(t *testing.T, at time.Time, seed int) model.StreamPoint {
	t.Helper()
	var p model.StreamPoint
	v := reflect.ValueOf(&p).Elem()
	for i := range v.NumField() {
		f := v.Field(i)
		name := v.Type().Field(i).Name
		n := (seed*7+i)%50 + 1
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

// TestCorrectActivityElevationFromDEM_PreservesStreamColumns runs the DEM
// correction against a synthetic raster tile and verifies that only altitude
// changes. Requires TEST_DATABASE_URL to be set.
func TestCorrectActivityElevationFromDEM_PreservesStreamColumns(t *testing.T) {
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

	corrected, gotSource, err := db.CorrectActivityElevationFromDEM(ctx, activityID)
	if err != nil {
		t.Fatalf("CorrectActivityElevationFromDEM: %v", err)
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

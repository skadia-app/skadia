package database

import (
	"context"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// remainingStreamLoads are the results of the per-activity stream reads
// that take the stored stream time range besides the three loaders of
// stream_time_range_test.go.
type remainingStreamLoads struct {
	streams       []model.StreamResponse
	light         []model.StreamPointLight
	coverage      streamCoverage
	nearFar       *model.StreamPoint
	nearMid       *model.StreamPoint
	devFields     []DeveloperFieldInfo
	po2           *model.DivePo2Stats
	gps           []GPSStreamPoint
	has           bool
	effective     []model.StreamPoint
	effUnwindowed bool
}

// remainingStreamLoadCount is the number of statements on activity_streams
// loadRemainingStreamLoads runs: one per read plus the effective load's
// windowed statement (never bounded by the stored range).
const remainingStreamLoadCount = 9

// streamTimeRangeLoadPoints is streamTimeRangePoints with heart rate on the
// window rows, pO2 and depth on a few rows (the highest pO2 on the row far
// after the window) and developer fields (one key only on the row far
// before the window).
func streamTimeRangeLoadPoints(start time.Time, n int) []model.StreamPoint {
	pts := streamTimeRangePoints(start, n)
	for i := range pts {
		p := &pts[i]
		if i > 0 && i < len(pts)-1 {
			hr := int16(120 + i%20)
			p.HeartRate = &hr
		}
		if i%7 == 0 || i == len(pts)-1 {
			po2, depth := 0.2+float64(i)*0.001, 3.0+float64(i)*0.1
			p.Po2, p.DepthM = &po2, &depth
		}
		if i%5 == 0 {
			p.DeveloperFields = map[string]any{"SyntheticNear": float64(i)}
		}
	}
	pts[0].DeveloperFields = map[string]any{"SyntheticFar": 1.0}
	return pts
}

// farEffectiveSource is an effective source whose window holds none of the
// activity's rows, so the effective load runs its unwindowed fallback.
func farEffectiveSource(id string, start time.Time) model.EffectiveStreamSources {
	from := start.Add(365 * 24 * time.Hour)
	to := from.Add(time.Hour)
	return model.EffectiveStreamSources{ActivityID: id, StartedAt: from, EndedAt: &to,
		DistanceSource: "file"}
}

func loadEffectiveFallback(t *testing.T, q Querier, src model.EffectiveStreamSources) ([]model.StreamPoint, bool) {
	t.Helper()
	var pts []model.StreamPoint
	unwindowed, err := queryEffectiveRows(context.Background(), q, effectiveFullLoad, src,
		func() { pts = pts[:0] },
		func(rows pgx.Rows) error {
			var s model.StreamPoint
			if err := rows.Scan(streamPointScanDest(&s)...); err != nil {
				return err
			}
			s.DeveloperFields, s.DeveloperFieldsFormat = splitStoredDeveloperFields(s.DeveloperFields)
			pts = append(pts, s)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	return pts, unwindowed
}

func loadRemainingStreamLoads(t *testing.T, db *DB, q Querier, userID, id string, start time.Time, far time.Time) remainingStreamLoads {
	t.Helper()
	ctx := context.Background()
	var out remainingStreamLoads
	var err error
	if out.streams, err = getStreams(ctx, q, id); err != nil {
		t.Fatal(err)
	}
	if out.light, err = getStreamPointsLightweight(ctx, q, id); err != nil {
		t.Fatal(err)
	}
	if out.coverage, err = storedStreamCoverage(ctx, q, id, nil); err != nil {
		t.Fatal(err)
	}
	if out.nearFar, err = getStreamPointNearTime(ctx, q, id, far); err != nil {
		t.Fatal(err)
	}
	if out.nearMid, err = getStreamPointNearTime(ctx, q, id, start.Add(37*time.Second+200*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	// This projection applies the range inside SQL under Request, not
	// through the raw-stream query recorder.
	if out.devFields, err = db.GetOwnedActivityDeveloperFields(ctx, userID, id); err != nil {
		t.Fatal(err)
	}
	if out.po2, err = getDivePo2Stats(ctx, q, id); err != nil {
		t.Fatal(err)
	}
	if out.gps, err = getActivityGPSStream(ctx, q, id); err != nil {
		t.Fatal(err)
	}
	if out.has, err = HasStreamPointsTx(ctx, q, id); err != nil {
		t.Fatal(err)
	}
	out.effective, out.effUnwindowed = loadEffectiveFallback(t, q, farEffectiveSource(id, start))
	return out
}

func assertRemainingStreamLoadsEqual(t *testing.T, stage string, got, want remainingStreamLoads) {
	t.Helper()
	if !reflect.DeepEqual(got.streams, want.streams) {
		t.Errorf("%s: streams differ (%d vs %d rows)", stage, len(got.streams), len(want.streams))
	}
	if !reflect.DeepEqual(got.light, want.light) {
		t.Errorf("%s: lightweight points differ (%d vs %d rows)", stage, len(got.light), len(want.light))
	}
	if !reflect.DeepEqual(got.coverage, want.coverage) {
		t.Errorf("%s: coverage %+v, want %+v", stage, got.coverage, want.coverage)
	}
	if !reflect.DeepEqual(got.nearFar, want.nearFar) || !reflect.DeepEqual(got.nearMid, want.nearMid) {
		t.Errorf("%s: nearest points %+v / %+v, want %+v / %+v", stage, got.nearFar, got.nearMid, want.nearFar, want.nearMid)
	}
	if !reflect.DeepEqual(got.devFields, want.devFields) {
		t.Errorf("%s: developer fields %+v, want %+v", stage, got.devFields, want.devFields)
	}
	if !reflect.DeepEqual(got.po2, want.po2) {
		t.Errorf("%s: pO2 stats %+v, want %+v", stage, got.po2, want.po2)
	}
	if !reflect.DeepEqual(got.gps, want.gps) {
		t.Errorf("%s: GPS streams differ (%d vs %d rows)", stage, len(got.gps), len(want.gps))
	}
	if got.has != want.has {
		t.Errorf("%s: has stream points %v, want %v", stage, got.has, want.has)
	}
	if got.effUnwindowed != want.effUnwindowed {
		t.Errorf("%s: effective unwindowed %v, want %v", stage, got.effUnwindowed, want.effUnwindowed)
	}
	assertStreamsEqual(t, stage+": effective fallback", got.effective, want.effective)
}

func TestStreamTimeRange_RemainingLoadsMatchUnbounded(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &DB{Pool: pool}
	start := time.Date(2026, 6, 14, 8, 0, 0, 0, time.UTC)
	id := insertRewriteTestActivity(t, ctx, pool, start)
	userID := streamTimeRangeFixtureOwner(t, ctx, pool, id)
	pts := streamTimeRangeLoadPoints(start, 120)
	if err := db.ReplaceStreams(ctx, id, pts); err != nil {
		t.Fatal(err)
	}
	far := pts[len(pts)-1].Time.Add(time.Hour)
	rec := &streamLoadRecorder{Pool: pool}

	bounded := loadRemainingStreamLoads(t, db, rec, userID, id, start, far)
	if b, u := rec.bounded(); b != remainingStreamLoadCount || u != 1 {
		t.Fatalf("valid range: %d bounded / %d unbounded statements, want %d / 1 (the effective window)",
			b, u, remainingStreamLoadCount)
	}
	// The rows far outside the activity window are part of every result.
	if len(bounded.streams) != len(pts) || len(bounded.light) != len(pts) || len(bounded.gps) != len(pts) ||
		len(bounded.effective) != len(pts) || !bounded.effUnwindowed || !bounded.has {
		t.Fatalf("bounded: %d / %d / %d / %d rows (unwindowed %v, has %v), want %d",
			len(bounded.streams), len(bounded.light), len(bounded.gps), len(bounded.effective),
			bounded.effUnwindowed, bounded.has, len(pts))
	}
	if bounded.coverage.points != int64(len(pts)) || bounded.coverage.counts["heart_rate"] != 120 || bounded.coverage.counts["position"] != int64(len(pts)) {
		t.Fatalf("bounded: unexpected recording coverage %+v", bounded.coverage)
	}
	if bounded.nearFar == nil || !bounded.nearFar.Time.Equal(pts[len(pts)-1].Time) {
		t.Fatalf("bounded: nearest point to the far time %+v, want the row at %v", bounded.nearFar, pts[len(pts)-1].Time)
	}
	// pO2 is stored as real: compare with a tolerance.
	if bounded.po2 == nil || math.Abs(bounded.po2.MaxPo2-*pts[len(pts)-1].Po2) > 1e-6 {
		t.Fatalf("bounded: pO2 stats %+v, want the maximum on the far row", bounded.po2)
	}
	if !hasStreamTimeRangeDeveloperField(bounded.devFields, "SyntheticFar") {
		t.Fatalf("bounded: developer fields %+v miss the key of the far row", bounded.devFields)
	}

	// Without a valid range the same statements run unbounded.
	if err := bumpStreamsRevTx(ctx, pool, id); err != nil {
		t.Fatal(err)
	}
	unbounded := loadRemainingStreamLoads(t, db, rec, userID, id, start, far)
	if b, u := rec.bounded(); b != 0 || u != remainingStreamLoadCount+1 {
		t.Fatalf("invalid range: %d bounded / %d unbounded statements, want 0 / %d", b, u, remainingStreamLoadCount+1)
	}
	assertRemainingStreamLoadsEqual(t, "valid vs invalid range", bounded, unbounded)

	// A valid empty range runs no stream statement besides the effective
	// window and answers what the unbounded statements answer for no rows.
	if err := db.DeleteStreams(ctx, id); err != nil {
		t.Fatal(err)
	}
	emptyBounded := loadRemainingStreamLoads(t, db, rec, userID, id, start, far)
	if b, u := rec.bounded(); b != 0 || u != 1 {
		t.Fatalf("empty range: %d bounded / %d unbounded statements, want 0 / 1", b, u)
	}
	if err := bumpStreamsRevTx(ctx, pool, id); err != nil {
		t.Fatal(err)
	}
	emptyUnbounded := loadRemainingStreamLoads(t, db, rec, userID, id, start, far)
	if b, u := rec.bounded(); b != 0 || u != remainingStreamLoadCount+1 {
		t.Fatalf("invalid empty range: %d bounded / %d unbounded statements, want 0 / %d", b, u, remainingStreamLoadCount+1)
	}
	assertRemainingStreamLoadsEqual(t, "empty: valid vs invalid range", emptyBounded, emptyUnbounded)
	if emptyBounded.streams == nil || len(emptyBounded.streams) != 0 || emptyBounded.light == nil || emptyBounded.has ||
		emptyBounded.devFields == nil || len(emptyBounded.devFields) != 0 || emptyBounded.nearFar != nil ||
		emptyBounded.po2 != nil || emptyBounded.coverage.points != 0 {
		t.Fatalf("empty range: %+v", emptyBounded)
	}
}

// A writer that commits a row outside the range between reading the range
// and the bounded statement makes each non-snapshot read fall back to the
// unbounded statement: the parameters after the activity id, the aggregates
// and the effective fallback see the new row.
func TestStreamTimeRange_RemainingLoadsFallBackOnConcurrentChange(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &DB{Pool: pool}
	start := time.Date(2026, 7, 2, 6, 0, 0, 0, time.UTC)
	pts := streamTimeRangeLoadPoints(start, 30)
	outside := start.Add(150 * 24 * time.Hour)

	type check struct {
		name string
		run  func(q Querier, id string) (ok bool, got any)
	}
	checks := []check{
		{"streams", func(q Querier, id string) (bool, any) {
			s, err := getStreams(ctx, q, id)
			if err != nil {
				t.Fatal(err)
			}
			return len(s) == len(pts)+1 && s[len(s)-1].Time.Equal(outside), len(s)
		}},
		{"channels", func(q Querier, id string) (bool, any) {
			c, err := storedStreamCoverage(ctx, q, id, nil)
			if err != nil {
				t.Fatal(err)
			}
			return c.counts["temperature_c"] == 1, c
		}},
		{"nearest point", func(q Querier, id string) (bool, any) {
			p, err := getStreamPointNearTime(ctx, q, id, outside.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			return p != nil && p.Time.Equal(outside), p
		}},
		{"pO2", func(q Querier, id string) (bool, any) {
			s, err := getDivePo2Stats(ctx, q, id)
			if err != nil {
				t.Fatal(err)
			}
			return s != nil && math.Abs(s.MaxPo2-1.5) < 1e-6, s
		}},
		{"effective fallback", func(q Querier, id string) (bool, any) {
			e, unwindowed := loadEffectiveFallback(t, q, farEffectiveSource(id, start))
			return unwindowed && len(e) == len(pts)+1 && e[len(e)-1].Time.Equal(outside), len(e)
		}},
	}
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			id := insertRewriteTestActivity(t, ctx, pool, start)
			if err := db.ReplaceStreams(ctx, id, pts); err != nil {
				t.Fatal(err)
			}
			rec := &streamLoadRecorder{Pool: pool, onBound: func() {
				if err := commitLateStreamTimeRangeRow(ctx, pool, id, outside); err != nil {
					t.Error(err)
				}
			}}
			ok, got := c.run(rec, id)
			b, _ := rec.bounded()
			if b != 1 {
				t.Fatalf("%d bounded statements, want 1 (then the fallback)", b)
			}
			if !ok {
				t.Fatalf("result %v misses the row committed during the bounded load", got)
			}
		})
	}
}

func streamTimeRangeFixtureOwner(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id string) string {
	t.Helper()
	var userID string
	if err := pool.QueryRow(ctx, `SELECT user_id FROM activities WHERE id = $1`, id).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	return userID
}

func hasStreamTimeRangeDeveloperField(fields []DeveloperFieldInfo, key string) bool {
	return slices.ContainsFunc(fields, func(f DeveloperFieldInfo) bool { return f.FieldKey == key })
}

func commitLateStreamTimeRangeRow(ctx context.Context, pool *pgxpool.Pool, id string, at time.Time) error {
	// A writer that does not carry the range (an older version, say).
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
            INSERT INTO activity_streams (activity_id, time, lat, lng, temperature_c, po2, depth_m, developer_fields)
            VALUES ($1, $2, -61.2, -131.4, 21, 1.5, 40, '{"SyntheticLate": 1}')`, id, at); err != nil {
			return err
		}
		return bumpStreamsRevTx(ctx, tx, id)
	})
}

type streamTimeRangeDeveloperFieldsTrace struct {
	beforeFields func()
}

func (tr *streamTimeRangeDeveloperFieldsTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if tr.beforeFields != nil && strings.Contains(data.SQL, "FROM public.skadia_activity_measurement_fields") {
		write := tr.beforeFields
		tr.beforeFields = nil
		write()
	}
	return ctx
}

func (*streamTimeRangeDeveloperFieldsTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestStreamTimeRange_DeveloperFieldsUseRequestSnapshot(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	start := time.Date(2026, 7, 2, 6, 0, 0, 0, time.UTC)
	id := insertRewriteTestActivity(t, ctx, pool, start)
	userID := streamTimeRangeFixtureOwner(t, ctx, pool, id)
	if err := (&DB{Pool: pool}).ReplaceStreams(ctx, id, streamTimeRangeLoadPoints(start, 30)); err != nil {
		t.Fatal(err)
	}

	var writeErr error
	trace := &streamTimeRangeDeveloperFieldsTrace{beforeFields: func() {
		writeErr = commitLateStreamTimeRangeRow(ctx, pool, id, start.Add(150*24*time.Hour))
	}}
	config := pool.Config()
	config.ConnConfig.Tracer = trace
	readPool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(readPool.Close)
	db := &DB{Pool: readPool}

	// The writer commits before the field statement, but after the request
	// snapshot began. Only the next request can see the newly stored key.
	before, err := db.GetOwnedActivityDeveloperFields(ctx, userID, id)
	if err != nil {
		t.Fatal(err)
	}
	if trace.beforeFields != nil || writeErr != nil {
		t.Fatalf("late write did not commit during the request: %v", writeErr)
	}
	if !hasStreamTimeRangeDeveloperField(before, "SyntheticFar") || hasStreamTimeRangeDeveloperField(before, "SyntheticLate") {
		t.Fatalf("first snapshot fields = %+v, want the original far key but not the late key", before)
	}
	after, err := db.GetOwnedActivityDeveloperFields(ctx, userID, id)
	if err != nil {
		t.Fatal(err)
	}
	if !hasStreamTimeRangeDeveloperField(after, "SyntheticFar") || !hasStreamTimeRangeDeveloperField(after, "SyntheticLate") {
		t.Fatalf("next snapshot fields = %+v, want both far and late keys", after)
	}
}

// The GPS row count of the track rebuild is bounded by the stored range: a
// range that (falsely) covers a single GPS row makes the rebuild see one
// row, while the correct range and an invalid one see every row.
func TestStreamTimeRange_TrackRebuildCountUsesRange(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &DB{Pool: pool}
	start := time.Date(2026, 8, 9, 7, 0, 0, 0, time.UTC)
	id := insertRewriteTestActivity(t, ctx, pool, start)
	pts := streamTimeRangePoints(start, 40)
	if err := db.ReplaceStreams(ctx, id, pts); err != nil {
		t.Fatal(err)
	}
	rebuild := func(stage string) bool {
		t.Helper()
		hasGPS, err := db.RebuildActivityTrack(ctx, id)
		if err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		return hasGPS
	}
	if !rebuild("valid range") {
		t.Fatal("valid range: rebuild found fewer than 2 GPS rows")
	}
	var pointCount int
	if err := pool.QueryRow(ctx, `SELECT point_count FROM activity_tracks WHERE activity_id = $1`, id).Scan(&pointCount); err != nil {
		t.Fatal(err)
	}
	if pointCount != len(pts) {
		t.Fatalf("valid range: track of %d points, want %d", pointCount, len(pts))
	}

	// A range valid at the current revision that covers one row only.
	if _, err := pool.Exec(ctx, `
		UPDATE activities SET stream_time_min = $2, stream_time_max = $2, stream_time_rev = streams_rev
		WHERE id = $1`, id, pts[5].Time); err != nil {
		t.Fatal(err)
	}
	if rebuild("single-row range") {
		t.Fatal("single-row range: rebuild counted rows outside the stored range")
	}

	if err := bumpStreamsRevTx(ctx, pool, id); err != nil {
		t.Fatal(err)
	}
	if !rebuild("invalid range") {
		t.Fatal("invalid range: rebuild found fewer than 2 GPS rows")
	}
}

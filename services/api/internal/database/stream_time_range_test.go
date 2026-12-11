package database

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type storedStreamTimeRange struct {
	lo, hi *time.Time
	valid  bool
	rev    int64
}

func readStoredStreamTimeRange(t *testing.T, pool *pgxpool.Pool, activityID string) storedStreamTimeRange {
	t.Helper()
	var r storedStreamTimeRange
	if err := pool.QueryRow(context.Background(), `
		SELECT stream_time_min, stream_time_max, COALESCE(stream_time_rev = streams_rev, false), streams_rev
		FROM activities WHERE id = $1`, activityID).Scan(&r.lo, &r.hi, &r.valid, &r.rev); err != nil {
		t.Fatalf("read stream time range: %v", err)
	}
	return r
}

func wantStreamTimeRange(t *testing.T, stage string, got storedStreamTimeRange, lo, hi time.Time) {
	t.Helper()
	if !got.valid || got.lo == nil || got.hi == nil || !got.lo.Equal(lo) || !got.hi.Equal(hi) {
		t.Fatalf("%s: range %v..%v valid=%v, want %v..%v valid", stage, got.lo, got.hi, got.valid, lo, hi)
	}
}

// streamTimeRangePoints returns n rows one second apart from start plus one
// row far before and one far after (other chunks of the hypertable, far
// outside any activity window).
func streamTimeRangePoints(start time.Time, n int) []model.StreamPoint {
	pts := make([]model.StreamPoint, 0, n+2)
	add := func(at time.Time, i int) {
		lat, lng := -61.2+float64(i)*1e-5, -131.4
		alt, spd, dist := 100.0+float64(i), 3.0, float64(i)*3
		pts = append(pts, model.StreamPoint{Time: at, Lat: &lat, Lng: &lng, AltitudeM: &alt, SpeedMS: &spd, DistanceM: &dist})
	}
	add(start.Add(-30*24*time.Hour), -1)
	for i := range n {
		add(start.Add(time.Duration(i)*time.Second), i)
	}
	add(start.Add(45*24*time.Hour+500*time.Millisecond), n)
	return pts
}

func TestStreamTimeRange_WritersKeepItExact(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &DB{Pool: pool}
	start := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	id := insertRewriteTestActivity(t, ctx, pool, start)

	if r := readStoredStreamTimeRange(t, pool, id); r.valid {
		t.Fatalf("new activity without init: range valid, want unknown")
	}
	// A plain insert into an activity with an unknown range keeps it unknown.
	if err := db.InsertStreams(ctx, id, streamTimeRangePoints(start, 5)); err != nil {
		t.Fatal(err)
	}
	if r := readStoredStreamTimeRange(t, pool, id); r.valid {
		t.Fatalf("insert into unknown range: valid, want unknown")
	}

	// A replacement deletes every row and widens from empty: exact.
	pts := streamTimeRangePoints(start, 60)
	if err := db.ReplaceStreams(ctx, id, pts); err != nil {
		t.Fatal(err)
	}
	lo, hi := pts[0].Time, pts[len(pts)-1].Time
	wantStreamTimeRange(t, "replace", readStoredStreamTimeRange(t, pool, id), lo, hi)

	// An insert widens.
	later := start.Add(90 * 24 * time.Hour)
	extra := streamTimeRangePoints(later, 3)[1:4]
	if err := db.InsertStreams(ctx, id, extra); err != nil {
		t.Fatal(err)
	}
	wantStreamTimeRange(t, "insert", readStoredStreamTimeRange(t, pool, id), lo, extra[2].Time)

	// In-place updates keep it.
	if err := db.UpdateStreamSpeeds(ctx, id, pts[1:10]); err != nil {
		t.Fatal(err)
	}
	before := readStoredStreamTimeRange(t, pool, id)
	wantStreamTimeRange(t, "speeds", before, lo, extra[2].Time)

	// The plain bump (any other writer) invalidates it.
	if err := bumpStreamsRevTx(ctx, pool, id); err != nil {
		t.Fatal(err)
	}
	if r := readStoredStreamTimeRange(t, pool, id); r.valid {
		t.Fatal("plain bump: range still valid")
	}

	// A replacement makes it exact again, also narrower.
	narrow := streamTimeRangePoints(start, 10)[1:11]
	if err := db.ReplaceStreams(ctx, id, narrow); err != nil {
		t.Fatal(err)
	}
	wantStreamTimeRange(t, "narrow replace", readStoredStreamTimeRange(t, pool, id), narrow[0].Time, narrow[9].Time)

	// Deleting every row leaves a valid empty range.
	if err := db.DeleteStreams(ctx, id); err != nil {
		t.Fatal(err)
	}
	r := readStoredStreamTimeRange(t, pool, id)
	if !r.valid || r.lo != nil || r.hi != nil {
		t.Fatalf("delete: %+v, want valid empty", r)
	}
	// A delete that finds nothing records the empty range without a bump.
	id2 := insertRewriteTestActivity(t, ctx, pool, start)
	if err := db.DeleteStreams(ctx, id2); err != nil {
		t.Fatal(err)
	}
	r2 := readStoredStreamTimeRange(t, pool, id2)
	if !r2.valid || r2.lo != nil || r2.rev != 0 {
		t.Fatalf("empty delete: %+v, want valid empty at rev 0", r2)
	}
	// A new activity marked empty widens from its first insert.
	id3 := insertRewriteTestActivity(t, ctx, pool, start)
	if err := InitNewActivityStreamTimeRangeTx(ctx, pool, id3); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertStreams(ctx, id3, pts); err != nil {
		t.Fatal(err)
	}
	wantStreamTimeRange(t, "init + insert", readStoredStreamTimeRange(t, pool, id3), lo, hi)
}

// streamTimeBoundRe matches the time predicate of a bounded load
// (streamTimeBoundSQL with any parameter numbers).
var streamTimeBoundRe = regexp.MustCompile(` AND time >= \$\d+ AND time <= \$\d+`)

// streamLoadRecorder records the statements of Query and can run a hook
// before the first one whose SQL carries the time bound.
type streamLoadRecorder struct {
	*pgxpool.Pool
	mu      sync.Mutex
	sqls    []string
	onBound func()
}

func (r *streamLoadRecorder) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.mu.Lock()
	r.sqls = append(r.sqls, sql)
	hook := r.onBound
	if streamTimeBoundRe.MatchString(sql) {
		r.onBound = nil
	} else {
		hook = nil
	}
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	return r.Pool.Query(ctx, sql, args...)
}

func (r *streamLoadRecorder) bounded() (bounded, unbounded int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.sqls {
		if !strings.Contains(s, "activity_streams") {
			continue
		}
		if streamTimeBoundRe.MatchString(s) {
			bounded++
		} else {
			unbounded++
		}
	}
	r.sqls = nil
	return bounded, unbounded
}

type streamLoadResults struct {
	points   []model.StreamPoint
	check    []model.StreamPoint
	coverage DEMCoverage
}

func loadStreamTimeRangeResults(t *testing.T, db *DB, q Querier, id string) streamLoadResults {
	t.Helper()
	ctx := context.Background()
	var out streamLoadResults
	var err error
	if out.points, err = getStreamPoints(ctx, q, id); err != nil {
		t.Fatal(err)
	}
	if out.check, err = loadValueCheckStream(ctx, q, id, 0); err != nil {
		t.Fatal(err)
	}
	if out.coverage, err = db.DEMCoverage(ctx, q, id); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestStreamTimeRange_LoadsMatchUnbounded(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &DB{Pool: pool}
	start := time.Date(2026, 4, 20, 7, 0, 0, 0, time.UTC)
	id := insertRewriteTestActivity(t, ctx, pool, start)
	pts := streamTimeRangePoints(start, 200)
	if err := db.ReplaceStreams(ctx, id, pts); err != nil {
		t.Fatal(err)
	}
	rec := &streamLoadRecorder{Pool: pool}

	bounded := loadStreamTimeRangeResults(t, db, rec, id)
	if b, u := rec.bounded(); b != 3 || u != 0 {
		t.Fatalf("valid range: %d bounded / %d unbounded loads, want 3 / 0", b, u)
	}
	if len(bounded.points) != len(pts) || len(bounded.check) != len(pts) || bounded.coverage.Points != len(pts) {
		t.Fatalf("bounded loads: %d / %d / %d rows, want %d (rows far outside the window included)",
			len(bounded.points), len(bounded.check), bounded.coverage.Points, len(pts))
	}

	// Without a valid range the same statements run unbounded.
	if err := bumpStreamsRevTx(ctx, pool, id); err != nil {
		t.Fatal(err)
	}
	unbounded := loadStreamTimeRangeResults(t, db, rec, id)
	if b, u := rec.bounded(); b != 0 || u != 3 {
		t.Fatalf("invalid range: %d bounded / %d unbounded loads, want 0 / 3", b, u)
	}
	assertStreamsEqual(t, "stream points", bounded.points, unbounded.points)
	assertStreamsEqual(t, "value check stream", bounded.check, unbounded.check)
	if bounded.coverage != unbounded.coverage {
		t.Fatalf("coverage: bounded %+v, unbounded %+v", bounded.coverage, unbounded.coverage)
	}

	// A valid empty range loads nothing without a stream query.
	if err := db.DeleteStreams(ctx, id); err != nil {
		t.Fatal(err)
	}
	empty := loadStreamTimeRangeResults(t, db, rec, id)
	if b, u := rec.bounded(); b != 0 || u != 0 {
		t.Fatalf("empty range: %d bounded / %d unbounded loads, want none", b, u)
	}
	if len(empty.points) != 0 || len(empty.check) != 0 || empty.coverage.Status != DEMCoverageNoGPS {
		t.Fatalf("empty range: %+v", empty)
	}
}

// A writer that commits between reading the range and the bounded load,
// with rows outside the range, makes the load fall back to the unbounded
// statement and return every row.
func TestStreamTimeRange_FallbackWhenStreamChangesDuringLoad(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &DB{Pool: pool}
	start := time.Date(2026, 5, 30, 6, 0, 0, 0, time.UTC)
	id := insertRewriteTestActivity(t, ctx, pool, start)
	pts := streamTimeRangePoints(start, 20)
	if err := db.ReplaceStreams(ctx, id, pts); err != nil {
		t.Fatal(err)
	}
	outside := start.Add(120 * 24 * time.Hour)
	rec := &streamLoadRecorder{Pool: pool, onBound: func() {
		// A writer that does not carry the range (an older version, say).
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `INSERT INTO activity_streams (activity_id, time, lat, lng) VALUES ($1, $2, -61.2, -131.4)`, id, outside); err != nil {
			t.Error(err)
			return
		}
		if err := bumpStreamsRevTx(ctx, tx, id); err != nil {
			t.Error(err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			t.Error(err)
		}
	}}
	got, err := getStreamPoints(ctx, rec, id)
	if err != nil {
		t.Fatal(err)
	}
	if b, u := rec.bounded(); b != 1 || u != 1 {
		t.Fatalf("%d bounded / %d unbounded loads, want 1 / 1", b, u)
	}
	if len(got) != len(pts)+1 || !got[len(got)-1].Time.Equal(outside) {
		t.Fatalf("got %d rows (last %v), want %d ending at %v", len(got), got[len(got)-1].Time, len(pts)+1, outside)
	}
}

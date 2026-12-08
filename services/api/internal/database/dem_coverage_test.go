package database

import (
	"context"
	"math"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Synthetic coordinate box of this file, far from any real data and from
// the boxes of the other DEM tests. Tiles are 0.001° per pixel.
const (
	demCovLat0     = -55.3
	demCovLng0     = -118.7
	demCovTileElev = 512.25 // exact in a 32-bit float band
)

// demCovTile inserts one synthetic tile of source whose upper left corner is
// (lng0, lat0), w×h pixels of 0.001°, and removes it when the test ends.
// nodata inserts a tile whose every pixel is NODATA.
func demCovTile(tb testing.TB, pool *pgxpool.Pool, source string, lng0, lat0 float64, w, h int, nodata bool) int {
	tb.Helper()
	return demCovTileScaled(tb, pool, source, lng0, lat0, w, h, 0.001, nodata)
}

func demCovTileScaled(tb testing.TB, pool *pgxpool.Pool, source string, lng0, lat0 float64, w, h int, scale float64, nodata bool) int {
	tb.Helper()
	band := `ST_AddBand(ST_MakeEmptyRaster($2::int, $3::int, $4::float8, $5::float8, $6::float8, -$6::float8, 0, 0, 4326),
		'32BF'::text, $7::float8, NULL)`
	value := demCovTileElev
	if nodata {
		band = `ST_AddBand(ST_MakeEmptyRaster($2::int, $3::int, $4::float8, $5::float8, $6::float8, -$6::float8, 0, 0, 4326),
		'32BF'::text, $7::float8, $7::float8)`
		value = -9999
	}
	var rid int
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, `+band+`)
		RETURNING rid`, source, w, h, lng0, lat0, scale, value).Scan(&rid); err != nil {
		tb.Fatalf("insert synthetic raster tile: %v", err)
	}
	tb.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
	})
	return rid
}

// demCovTrack returns n positions eastwards from (lng0, lat) every step
// degrees of longitude.
func demCovTrack(lng0, lat, step float64, n int) []demCoveragePoint {
	pts := make([]demCoveragePoint, n)
	for i := range n {
		pts[i] = demCoveragePoint{lat: lat, lng: lng0 + float64(i)*step}
	}
	return pts
}

// demCovInsert stores pts as one stream row per second from start and
// returns the activity.
func demCovInsert(tb testing.TB, pool *pgxpool.Pool, pts []demCoveragePoint, extra ...model.StreamPoint) string {
	tb.Helper()
	ctx := context.Background()
	t, ok := tb.(*testing.T)
	var activityID string
	start := time.Date(2026, 5, 2, 8, 0, 0, 0, time.UTC)
	if ok {
		activityID = insertRewriteTestActivity(t, ctx, pool, start)
	} else {
		activityID = demCovInsertActivityTB(tb, pool, start)
	}
	db := &DB{Pool: pool}
	streams := make([]model.StreamPoint, 0, len(pts)+len(extra))
	for i, p := range pts {
		lat, lng, alt := p.lat, p.lng, 500.0
		streams = append(streams, model.StreamPoint{Time: start.Add(time.Duration(i) * time.Second), Lat: &lat, Lng: &lng, AltitudeM: &alt})
	}
	for i, p := range extra {
		p.Time = start.Add(time.Duration(len(pts)+i) * time.Second)
		streams = append(streams, p)
	}
	// ReplaceStreams, like the importer: the stored stream time range is
	// valid, so DEMCoverage takes its bounded load.
	if err := db.ReplaceStreams(ctx, activityID, streams); err != nil {
		tb.Fatalf("ReplaceStreams: %v", err)
	}
	return activityID
}

// demCovInsertActivityTB inserts a user and an activity for a benchmark.
func demCovInsertActivityTB(tb testing.TB, pool *pgxpool.Pool, start time.Time) string {
	tb.Helper()
	ctx := context.Background()
	var userID, activityID string
	name := "dem-coverage-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source) VALUES ($1, $2, 'test') RETURNING id`,
		name, name+"@example.test").Scan(&userID); err != nil {
		tb.Fatalf("insert user: %v", err)
	}
	tb.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at) VALUES ($1, 'cycling', $2) RETURNING id`,
		userID, start).Scan(&activityID); err != nil {
		tb.Fatalf("insert activity: %v", err)
	}
	return activityID
}

func demCovCheck(t *testing.T, db *DB, activityID string) DEMCoverage {
	t.Helper()
	c, err := db.DEMCoverage(context.Background(), db.Pool, activityID)
	if err != nil {
		t.Fatalf("DEMCoverage: %v", err)
	}
	return c
}

// A track 0.002°–0.038° east of the corner of a 40×40 tile, about 2.3 km.
func demCovInsideTrack(lng0 float64) []demCoveragePoint {
	return demCovTrack(lng0+0.002, demCovLat0-0.02, 0.0001, 361)
}

func TestDEMCoverage_Complete(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	lng0 := demCovLng0
	demCovTile(t, pool, "lidar_dc_"+uuid.NewString()[:8], lng0, demCovLat0, 40, 40, false)
	id := demCovInsert(t, pool, demCovInsideTrack(lng0))

	c := demCovCheck(t, db, id)
	if c.Status != DEMCoverageComplete || c.Pct != 100 || c.Points != 361 || c.Tested < 3 || c.Tested >= c.Points {
		t.Errorf("coverage = %+v, want complete 100 %% of a sample of 361 points", c)
	}
}

func TestDEMCoverage_Glo30Complete(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	lng0 := demCovLng0 + 0.1
	demCovTile(t, pool, "glo30", lng0, demCovLat0, 40, 40, false)
	id := demCovInsert(t, pool, demCovInsideTrack(lng0))

	if c := demCovCheck(t, db, id); c.Status != DEMCoverageComplete || c.Pct != 100 {
		t.Errorf("coverage = %+v, want complete", c)
	}
}

func TestDEMCoverage_HalfOutsideIsPartial(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	lng0 := demCovLng0 + 0.2
	demCovTile(t, pool, "lidar_dc_"+uuid.NewString()[:8], lng0, demCovLat0, 40, 40, false)
	// 0.020°–0.060°: the first half lies on the tile, the second east of it.
	id := demCovInsert(t, pool, demCovTrack(lng0+0.0201, demCovLat0-0.02, 0.0001, 399))

	c := demCovCheck(t, db, id)
	if c.Status != DEMCoveragePartial || math.Abs(c.Pct-50) > 5 {
		t.Errorf("coverage = %+v, want partial about 50 %%", c)
	}
	if math.Round(c.Pct*10) != c.Pct*10 {
		t.Errorf("pct %v has more than one decimal", c.Pct)
	}
}

func TestDEMCoverage_OutsideAllTilesIsNone(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	lng0 := demCovLng0 + 0.3
	id := demCovInsert(t, pool, demCovInsideTrack(lng0))

	if c := demCovCheck(t, db, id); c.Status != DEMCoverageNone || c.Pct != 0 || c.Points != 361 {
		t.Errorf("coverage = %+v, want none", c)
	}
}

func TestDEMCoverage_NonUsableSourceIsNone(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	lng0 := demCovLng0 + 0.4
	demCovTile(t, pool, "synthetic_coarse_"+uuid.NewString()[:8], lng0, demCovLat0, 40, 40, false)
	id := demCovInsert(t, pool, demCovInsideTrack(lng0))

	if c := demCovCheck(t, db, id); c.Status != DEMCoverageNone {
		t.Errorf("coverage = %+v, want none (the elevation model does not sample this source)", c)
	}
}

// The coverage check tests the tile footprint: a NODATA tile covers the
// track there, while the DEM rewrite has no value and counts every point as
// uncovered.
func TestDEMCoverage_NodataTileFootprintCovers(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	lng0 := demCovLng0 + 0.5
	demCovTile(t, pool, "lidar_dc_"+uuid.NewString()[:8], lng0, demCovLat0, 40, 40, true)
	id := demCovInsert(t, pool, demCovInsideTrack(lng0))

	if c := demCovCheck(t, db, id); c.Status != DEMCoverageComplete {
		t.Errorf("coverage = %+v, want complete (footprint of a NODATA tile)", c)
	}

	streams, err := db.GetStreamPoints(context.Background(), id)
	if err != nil {
		t.Fatalf("GetStreamPoints: %v", err)
	}
	stats, err := applyDEMCorrection(context.Background(), pool, streams, selectedDEMPolicy)
	if err != nil {
		t.Fatalf("applyDEMCorrection: %v", err)
	}
	if stats.Uncovered != len(streams) || stats.Corrected != 0 || stats.Source != "none" {
		t.Errorf("stats = %+v, want every point uncovered", stats)
	}
}

func TestDEMCoverage_NoGPS(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	empty := demCovInsert(t, pool, nil)
	if c := demCovCheck(t, db, empty); c.Status != DEMCoverageNoGPS || c.Points != 0 || c.Tested != 0 {
		t.Errorf("no rows: coverage = %+v, want no_gps", c)
	}

	alt := 400.0
	hr := int16(120)
	noPos := demCovInsert(t, pool, nil,
		model.StreamPoint{AltitudeM: &alt, HeartRate: &hr},
		model.StreamPoint{AltitudeM: &alt})
	if c := demCovCheck(t, db, noPos); c.Status != DEMCoverageNoGPS {
		t.Errorf("rows without position: coverage = %+v, want no_gps", c)
	}
}

// The rewrite rewrites every stored row, so the rows after the end of the
// activity window are tested too.
func TestDEMCoverage_RowsOutsideWindowCount(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	lng0 := demCovLng0 + 0.6
	// The tile covers only the eastern half of the track: the rows after
	// the activity window.
	demCovTile(t, pool, "lidar_dc_"+uuid.NewString()[:8], lng0+0.02, demCovLat0, 40, 40, false)
	pts := demCovTrack(lng0+0.0001, demCovLat0-0.02, 0.0001, 399)
	id := demCovInsert(t, pool, pts)
	// The window ends after the first 150 rows (one row per second), all
	// west of the tile.
	if _, err := pool.Exec(ctx, `UPDATE activities SET ended_at = started_at + interval '150 seconds' WHERE id = $1`, id); err != nil {
		t.Fatalf("set ended_at: %v", err)
	}

	c := demCovCheck(t, db, id)
	if c.Points != len(pts) || c.Status != DEMCoveragePartial {
		t.Errorf("coverage = %+v, want partial over all %d stored rows", c, len(pts))
	}
}

func TestSampleDEMCoveragePoints(t *testing.T) {
	if got := sampleDEMCoveragePoints(nil); len(got) != 0 {
		t.Errorf("nil: %d points", len(got))
	}
	one := []demCoveragePoint{{lat: 1, lng: 2}}
	if got := sampleDEMCoveragePoints(one); !slices.Equal(got, one) {
		t.Errorf("one point: %v", got)
	}

	// Uneven spacing: 7 m, then a jump of about 640 m, then 30 m steps.
	var pts []demCoveragePoint
	for i := range 50 {
		pts = append(pts, demCoveragePoint{lat: demCovLat0, lng: demCovLng0 + float64(i)*0.0001})
	}
	pts = append(pts, demCoveragePoint{lat: demCovLat0, lng: demCovLng0 + 0.015})
	for i := range 60 {
		pts = append(pts, demCoveragePoint{lat: demCovLat0 - float64(i+1)*0.00027, lng: demCovLng0 + 0.015})
	}

	got := sampleDEMCoveragePoints(pts)
	if got[0] != pts[0] || got[len(got)-1] != pts[len(pts)-1] {
		t.Fatalf("first/last not kept: %v … %v", got[0], got[len(got)-1])
	}
	if len(got) >= len(pts) || len(got) < 3 {
		t.Fatalf("kept %d of %d points", len(got), len(pts))
	}
	// Every kept point but the last is at least 100 m from its predecessor,
	// and every dropped point lies within 100 m of the last kept one before it.
	for i := 1; i < len(got)-1; i++ {
		if d := geo.DistanceHaversine(got[i-1].lat, got[i-1].lng, got[i].lat, got[i].lng); d < demCoverageSpacingM {
			t.Errorf("kept point %d only %.1f m from the previous one", i, d)
		}
	}
	k := 0
	for _, p := range pts {
		if k+1 < len(got) && p == got[k+1] {
			k++
			continue
		}
		if p == got[k] {
			continue
		}
		if d := geo.DistanceHaversine(got[k].lat, got[k].lng, p.lat, p.lng); d >= demCoverageSpacingM {
			t.Errorf("dropped point %v is %.1f m from the last kept one", p, d)
		}
	}
}

func TestDEMCoverageResult(t *testing.T) {
	cases := []struct {
		covered, tested int
		status          string
		pct             float64
	}{
		{0, 0, DEMCoverageNoGPS, 0},
		{10, 10, DEMCoverageComplete, 100},
		{0, 10, DEMCoverageNone, 0},
		{5, 10, DEMCoveragePartial, 50},
		{1, 3, DEMCoveragePartial, 33.3},
		{9999, 10000, DEMCoveragePartial, 99.9},
		{1, 10000, DEMCoveragePartial, 0.1},
	}
	for _, c := range cases {
		got := demCoverageResult(c.covered, c.tested, c.tested)
		if got.Status != c.status || got.Pct != c.pct || got.Tested != c.tested {
			t.Errorf("%d of %d: %+v, want %s %.1f", c.covered, c.tested, got, c.status, c.pct)
		}
	}
}

func TestDEMUsableSourcesSQL(t *testing.T) {
	want := `(source LIKE 'lidar_%' OR source = 'eea10' OR source = 'glo30')`
	if got := demUsableSourcesSQL(); got != want {
		t.Errorf("demUsableSourcesSQL() = %s, want %s", got, want)
	}
}

// TestDEMUsableSourcesMatchGetElevation fails when dem.get_elevation samples
// other sources than demUsableSources: a migration that changes the
// function must update the list.
func TestDEMUsableSourcesMatchGetElevation(t *testing.T) {
	pool := testdb.Open(t)
	var def string
	if err := pool.QueryRow(context.Background(),
		`SELECT pg_get_functiondef('dem.get_elevation(geometry)'::regprocedure)`).Scan(&def); err != nil {
		t.Fatalf("read dem.get_elevation: %v", err)
	}
	re := regexp.MustCompile(`(?i)\bsource\s+(?:LIKE|=)\s+'([^']*)'`)
	var got []string
	for _, m := range re.FindAllStringSubmatch(def, -1) {
		got = append(got, m[1])
	}
	slices.Sort(got)
	got = slices.Compact(got)
	want := slices.Clone(demUsableSources)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("dem.get_elevation samples sources %v, demUsableSources is %v", got, want)
	}
}

func TestDEMTileFingerprint(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	before, err := DEMTileFingerprint(ctx, pool)
	if err != nil {
		t.Fatalf("DEMTileFingerprint: %v", err)
	}
	demCovTile(t, pool, "synthetic_coarse_"+uuid.NewString()[:8], demCovLng0+0.7, demCovLat0, 4, 4, false)
	if got, _ := DEMTileFingerprint(ctx, pool); got != before {
		t.Errorf("a non-usable tile changed the fingerprint: %s → %s", before, got)
	}
	rid := demCovTile(t, pool, "lidar_dc_"+uuid.NewString()[:8], demCovLng0+0.7, demCovLat0, 4, 4, false)
	after, err := DEMTileFingerprint(ctx, pool)
	if err != nil {
		t.Fatalf("DEMTileFingerprint: %v", err)
	}
	if after == before || !regexp.MustCompile(`^\d+:`+strconv.Itoa(rid)+`$`).MatchString(after) {
		t.Errorf("fingerprint after a usable tile = %s (before %s, rid %d)", after, before, rid)
	}
}

// applyDEMCorrection counts every branch: corrected, rejected beyond the
// deviation limit, uncovered and rows without a position (cleared).
func TestApplyDEMCorrection_Stats(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	lng0 := demCovLng0 + 0.8
	source := "lidar_dc_" + uuid.NewString()[:8]
	demCovTile(t, pool, source, lng0, demCovLat0, 40, 40, false)

	build := func() []model.StreamPoint {
		mk := func(lat, lng *float64, alt float64) model.StreamPoint {
			a := alt
			return model.StreamPoint{Lat: lat, Lng: lng, AltitudeM: &a}
		}
		inLat, inLng := demCovLat0-0.02, lng0+0.01
		in2Lng := lng0 + 0.02
		outLng := lng0 + 0.2
		return []model.StreamPoint{
			mk(&inLat, &inLng, demCovTileElev-12),   // corrected
			mk(&inLat, &in2Lng, demCovTileElev+100), // rejected (> 50 m off)
			mk(&inLat, &outLng, 300),                // uncovered
			mk(nil, nil, 450),                       // unpositioned
		}
	}

	streams := build()
	stats, err := applyDEMCorrection(ctx, pool, streams, selectedDEMPolicy)
	if err != nil {
		t.Fatalf("applyDEMCorrection: %v", err)
	}
	want := DEMRewriteStats{GPSPoints: 3, Corrected: 1, Uncovered: 1, Rejected: 1, Unpositioned: 1, Source: source}
	if stats != want {
		t.Errorf("stats = %+v, want %+v", stats, want)
	}
	if *streams[0].AltitudeM != demCovTileElev || *streams[1].AltitudeM != demCovTileElev+100 ||
		*streams[2].AltitudeM != 300 || streams[3].AltitudeM != nil {
		t.Errorf("altitudes after the rewrite: %v %v %v %v", *streams[0].AltitudeM, *streams[1].AltitudeM, *streams[2].AltitudeM, streams[3].AltitudeM)
	}

	streams = build()
	stats, err = applyDEMCorrection(ctx, pool, streams, DEMRewritePolicy{MaxDeviationM: 0, ClearUnpositioned: true})
	if err != nil {
		t.Fatalf("applyDEMCorrection without limit: %v", err)
	}
	if stats.Corrected != 2 || stats.Rejected != 0 || *streams[1].AltitudeM != demCovTileElev {
		t.Errorf("without deviation limit: stats %+v, altitude %v; want the off point corrected", stats, *streams[1].AltitudeM)
	}

	// Nothing corrected: the rows without a position keep their altitude.
	streams = build()[2:]
	stats, err = applyDEMCorrection(ctx, pool, streams, selectedDEMPolicy)
	if err != nil {
		t.Fatalf("applyDEMCorrection uncovered: %v", err)
	}
	if stats.Corrected != 0 || stats.Unpositioned != 0 || streams[1].AltitudeM == nil || stats.Source != "none" {
		t.Errorf("nothing corrected: stats %+v, unpositioned altitude %v; want it kept", stats, streams[1].AltitudeM)
	}
}

// BenchmarkDEMCoverage50k checks a 50 000-point activity over a grid of
// 400 tiles of 256×256 pixels at about 30 m resolution.
func BenchmarkDEMCoverage50k(b *testing.B) {
	pool := testdb.Open(b)
	db := &DB{Pool: pool}
	const scale = 1.0 / 3600
	lng0, lat0 := -112.0, -58.0
	for i := range 20 {
		for j := range 20 {
			demCovTileScaled(b, pool, "lidar_dcb_"+uuid.NewString()[:8],
				lng0+float64(i)*256*scale, lat0-float64(j)*256*scale, 256, 256, scale, false)
		}
	}
	id := demCovInsert(b, pool, demCovBenchTrack(lng0, lat0, 50000))
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		if _, err := db.DEMCoverage(ctx, pool, id); err != nil {
			b.Fatal(err)
		}
	}
}

// demCovBenchTrack returns n points 4 m apart on a circle of 30 km radius
// inside the benchmark grid whose upper left corner is (lng0, lat0): about
// 200 km, a long recording at one point per second.
func demCovBenchTrack(lng0, lat0 float64, n int) []demCoveragePoint {
	const radiusM, stepM = 30000.0, 4.0
	cLat, cLng := lat0-0.71, lng0+0.71
	cosC := math.Cos(cLat * math.Pi / 180)
	pts := make([]demCoveragePoint, n)
	for i := range n {
		a := float64(i) * stepM / radiusM
		pts[i] = demCoveragePoint{
			lat: cLat - radiusM*math.Cos(a)/111320,
			lng: cLng + radiusM*math.Sin(a)/(111320*cosC),
		}
	}
	return pts
}

// Points on the border of a tile are covered (inclusive like
// ST_Intersects), and a track spanning many probe runs finds the tiles of
// each run.
func TestDEMCoverage_TileBorderAndManyRuns(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	lng0 := demCovLng0 + 0.9
	demCovTile(t, pool, "lidar_dc_"+uuid.NewString()[:8], lng0, demCovLat0, 40, 40, false)
	border := []demCoveragePoint{
		{lat: demCovLat0, lng: lng0},                // upper left corner
		{lat: demCovLat0 - 0.02, lng: lng0},         // western edge
		{lat: demCovLat0 - 0.02, lng: lng0 + 0.041}, // one pixel east of the tile
	}
	if n, err := countDEMFootprintCovered(ctx, pool, border); err != nil || n != 2 {
		t.Errorf("border points covered = %d (%v), want 2", n, err)
	}

	// 200 points, every second one inside: 7 runs of demCoverageChunk.
	var pts []demCoveragePoint
	for i := range 200 {
		lng := lng0 + 0.0001*float64(i%100+1)
		if i%2 == 1 {
			lng += 0.1
		}
		pts = append(pts, demCoveragePoint{lat: demCovLat0 - 0.01, lng: lng})
	}
	if n, err := countDEMFootprintCovered(ctx, pool, pts); err != nil || n != 100 {
		t.Errorf("covered = %d (%v), want 100", n, err)
	}
}

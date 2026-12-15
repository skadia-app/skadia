package database

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const geofenceSquare = `{"type":"Polygon","coordinates":[[[-0.001,-0.001],[0.001,-0.001],[0.001,0.001],[-0.001,0.001],[-0.001,-0.001]]]}`

func TestGeofenceTrackAndDwell(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	uid := uuid.NewString()
	exec(`INSERT INTO users (id, username, email, registration_source) VALUES ($1,$2,$3,'test')`,
		uid, "dwell-"+uid[:8], uid+"@example.test")
	type fix struct {
		sec             int
		lat, lon        float64
		speed, distance any
	}
	add := func(points ...fix) string {
		t.Helper()
		id := uuid.NewString()
		start := time.Date(2041, 1, 1, 0, 0, 0, 0, time.UTC)
		exec(`INSERT INTO activities (id,user_id,sport_type,started_at,has_gps)
			VALUES ($1,$2,'running',$3,true)`, id, uid, start)
		for _, p := range points {
			exec(`INSERT INTO activity_streams (activity_id,time,lat,lng,speed_ms,distance_m)
				VALUES ($1,$2,$3,$4,$5,$6)`, id, start.Add(time.Duration(p.sec)*time.Second), p.lat, p.lon, p.speed, p.distance)
		}
		if err := ensureActivityTrackOn(ctx, tx, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	start := fix{0, 0, 0, nil, nil}
	finish := fix{60, 0, 0, nil, nil}
	empty := add()
	disabled := add(start, finish)
	exec(`UPDATE activities SET has_gps = false WHERE id = $1`, disabled)
	stale := add(start, finish)
	exec(`UPDATE activities SET stream_time_min = now(), stream_time_max = now(), stream_time_rev = streams_rev - 1 WHERE id = $1`, stale)
	// Track intersections can use the line between two fixes. Only original
	// samples within the zone are eligible for a stop.
	tests := []struct {
		name, id                string
		track, presence, minute bool
	}{
		{"single", add(start), true, true, false},
		{"single outside", add(fix{0, 0, 1, nil, nil}), false, false, false},
		{"outside bbox", add(fix{0, 0, 1, nil, nil}, fix{60, 0, 1, nil, nil}), false, false, false},
		{"crossing", add(fix{0, 0, 1, nil, nil}, fix{60, 0, -1, nil, nil}), true, false, false},
		{"round trip", add(start, fix{30, 0, 1, 0, nil}, fix{3600, 0, 0, 0, nil}), true, true, false},
		{"eight hour pause", add(start, fix{28800, 0, 0, nil, nil}), true, true, true},
		{"missing speed first fix", add(start, fix{60, 0, 0.0005, nil, nil}), true, true, true},
		{"fast first interval", add(start, fix{10, 0, 0.0005, 0, nil}, finish), true, true, false},
		{"distance jump", add(fix{0, 0, 0, 0, 0}, fix{60, 0, 0, 0, 120}), true, true, false},
		{"distance reset", add(fix{0, 0, 0, 0, 100}, fix{60, 0, 0, 0, 0}), true, true, true},
		{"speed threshold", add(fix{0, 0, 0, 2, nil}, fix{60, 0, 0, 2, nil}), true, false, false},
		{"slow", add(fix{0, 0, 0, 1.999, nil}, fix{60, 0, 0, 1.999, nil}), true, true, true},
		{"fast midpoint", add(start, fix{30, 0, 0, 2, nil}, finish), true, true, false},
		{"duplicate timestamp", add(start, start, finish), true, true, true},
		{"duplicate only", add(start, start), true, true, false},
		{"stale time bounds", stale, true, true, true},
	}
	ids := []string{empty, disabled}
	for _, tc := range tests {
		ids = append(ids, tc.id)
	}
	check := func(label string, got map[string]bool, err error, column int) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		for _, id := range []string{empty, disabled} {
			if _, ok := got[id]; ok {
				t.Errorf("%s returned a result for a trackless activity", label)
			}
		}
		for _, tc := range tests {
			want := [3]bool{tc.track, tc.presence, tc.minute}[column]
			if v, ok := got[tc.id]; !ok || v != want {
				t.Errorf("%s %s: got %v present=%v, want %v", label, tc.name, v, ok, want)
			}
		}
	}
	for i, kind := range []string{"track", "presence", "minute"} {
		var circle, poly map[string]bool
		var circleErr, polyErr error
		if i == 0 {
			circle, circleErr = db.BatchTrackIntersectsCircleTx(ctx, tx, ids, 0, 0, 100)
			poly, polyErr = db.BatchTrackIntersectsPolygonTx(ctx, tx, ids, geofenceSquare)
		} else {
			circle, circleErr = db.BatchDwellInCircleTx(ctx, tx, ids, 0, 0, 100, (i-1)*60)
			poly, polyErr = db.BatchDwellInPolygonTx(ctx, tx, ids, geofenceSquare, (i-1)*60)
		}
		check(kind+" circle", circle, circleErr, i)
		check(kind+" polygon", poly, polyErr, i)
	}

	withHole := `{"type":"Polygon","coordinates":[[[-1,-1],[1,-1],[1,1],[-1,1],[-1,-1]],[[-0.1,-0.1],[-0.1,0.1],[0.1,0.1],[0.1,-0.1],[-0.1,-0.1]]]}`
	crossed := `{"type":"Polygon","coordinates":[[[-1,-1],[1,1],[1,-1],[-1,1],[-1,-1]]]}`
	for polygon, want := range map[string]bool{withHole: true, crossed: false, `{"type":"Point","coordinates":[0,0]}`: false} {
		if valid, err := IsValidGeofencePolygon(ctx, tx, polygon); err != nil || valid != want {
			t.Fatalf("polygon validity: %v, %v, want %v", valid, err, want)
		}
	}
	boundary := add(fix{0, 0, 0.1, 0, nil}, fix{60, 0, 0.1, 0, nil})
	hole := add(start, finish)
	got, err := db.BatchDwellInPolygonTx(ctx, tx, []string{hole, boundary}, withHole, 60)
	if err != nil || len(got) != 2 || got[hole] || !got[boundary] {
		t.Fatalf("hole and boundary: %v, %v", got, err)
	}
	for _, tc := range []struct{ lat, lon, otherLon float64 }{
		{0, 179.9998, -179.9998},
		{89.9998, 0, 180},
		{-89.9998, 0, 180},
	} {
		id := add(fix{0, tc.lat, tc.otherLon, 0, nil}, fix{60, tc.lat, tc.otherLon, 0, nil})
		got, err := db.BatchDwellInCircleTx(ctx, tx, []string{id}, tc.lat, tc.lon, 100, 60)
		if err != nil || !got[id] {
			t.Errorf("circle %+v: %v, %v", tc, got, err)
		}
	}
}

func TestGeofenceDwellCompressedReadonly(t *testing.T) {
	ctx := t.Context()
	window := testdb.CompressedWindowDatabase
	f := testdb.NewCompressedFixture(t, ctx, window, testdb.CompressedFixtureOptions{})
	start := window.Start.Add(21 * 24 * time.Hour)
	const points = 8 * 3600
	var ids []string
	for i := range 3 {
		id := f.AddActivity(t, ctx, f.OwnerID, start.Add(time.Duration(i)*14*24*time.Hour), points)
		ids = append(ids, id)
	}
	foreign := f.AddActivity(t, ctx, f.ForeignID, start.Add(24*time.Hour), points)
	all := append(ids, foreign)
	db := &DB{Pool: f.Pool}
	for _, id := range all {
		if _, err := f.Pool.Exec(ctx, `UPDATE activities SET has_gps = true, stream_time_min=started_at,
			stream_time_max=started_at + interval '8 hours', stream_time_rev=streams_rev WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
		if err := db.EnsureActivityTrack(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	f.Compress(t, ctx)
	tx, err := testdb.OpenReadonly(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, f.OwnerID); err != nil {
		t.Fatal(err)
	}
	var restricted bool
	if err := tx.QueryRow(ctx, `SELECT current_user = public.skadia_db_role('skadia_readonly')
		AND current_setting('statement_timeout')::interval = interval '5 seconds'`).Scan(&restricted); err != nil || !restricted {
		t.Fatalf("readonly timeout: %v, %v", restricted, err)
	}
	for _, r := range []float64{500, 1000, 2000} {
		before := time.Now()
		got, err := db.BatchDwellInCircleTx(ctx, tx, all, -47.6, -132.4, r, 60)
		if err != nil || len(got) != len(ids) {
			t.Fatalf("compressed circle %v: %v, %v", r, got, err)
		}
		for _, id := range ids {
			if v, ok := got[id]; !ok || v {
				t.Errorf("want false for intermittent travel, got %v present=%v", v, ok)
			}
		}
		t.Logf("compressed circle %.0f m: %s (%d valid points)", r, time.Since(before), len(ids)*points)
	}
	polygon := `{"type":"Polygon","coordinates":[[[-133,-48],[-132,-48],[-132,-47],[-133,-47],[-133,-48]]]}`
	before := time.Now()
	got, err := db.BatchDwellInPolygonTx(ctx, tx, all, polygon, 0)
	if err != nil || len(got) != len(ids) {
		t.Fatalf("compressed polygon: %v, %v", got, err)
	}
	for _, id := range ids {
		if !got[id] {
			t.Errorf("compressed polygon missing valid sample")
		}
	}
	t.Logf("compressed polygon: %s", time.Since(before))
	w, s, e, n := circleBounds(-47.6, -132.4, 500)
	rows, err := tx.Query(ctx, `EXPLAIN (ANALYZE, TIMING OFF, SUMMARY ON) `+circleZoneSQL+dwellSQL,
		all, 60, -132.4, -47.6, 500, w, s, e, n)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var summary []string
	for _, line := range plan {
		if strings.Contains(line, "Execution Time") || strings.Contains(line, "Planning Time") ||
			strings.Contains(line, "DecompressChunk") || strings.Contains(line, "ChunkAppend") || strings.Contains(line, "ColumnarScan") {
			summary = append(summary, strings.TrimSpace(line))
		}
	}
	t.Logf("EXPLAIN: %s", strings.Join(summary, "\n"))
}

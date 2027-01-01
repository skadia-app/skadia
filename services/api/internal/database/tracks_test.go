package database

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestRebuildActivityHeatmap_MissingActivityNoOp(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	if err := db.RebuildActivityHeatmapAtomic(context.Background(), uuid.NewString(), uuid.NewString()); err != nil {
		t.Fatalf("RebuildActivityHeatmapAtomic for missing activity returned error: %v", err)
	}
}

func TestRebuildActivityHeatmap_ExcludedAndConcurrentNoDuplicates(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	userID := uuid.NewString()
	actID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "hm-test-"+userID[:8], "hm-test-"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	if _, err := pool.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, title, started_at, has_gps, exclude_from_heatmap, is_group_secondary)
		 VALUES ($1, $2, 'running', 'HM Test', $3, true, false, false)`,
		actID, userID, time.Now().UTC(),
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
		 VALUES ($1,
		   ST_SetSRID(ST_MakeLine(ARRAY[ST_MakePoint(11.0, 47.0), ST_MakePoint(11.001, 47.001)]), 4326),
		   ST_SetSRID(ST_MakeLine(ARRAY[ST_MakePoint(11.0, 47.0), ST_MakePoint(11.001, 47.001)]), 4326),
		   ST_Envelope(ST_SetSRID(ST_MakeLine(ARRAY[ST_MakePoint(11.0, 47.0), ST_MakePoint(11.001, 47.001)]), 4326)),
		   2)`,
		actID,
	); err != nil {
		t.Fatalf("insert track: %v", err)
	}

	// Concurrent RebuildActivityHeatmapAtomic calls must serialize on the advisory lock
	// and never duplicate heatmap_lines rows.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() {
			errs <- db.RebuildActivityHeatmapAtomic(ctx, userID, actID)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent RebuildActivityHeatmapAtomic failed: %v", err)
		}
	}

	var lineCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM heatmap_lines WHERE activity_id = $1`, actID).Scan(&lineCount); err != nil {
		t.Fatalf("count heatmap_lines: %v", err)
	}
	if lineCount != 1 {
		t.Fatalf("heatmap_lines count after concurrent rebuilds = %d, want 1", lineCount)
	}

	// Rebuilding an excluded recording preserves its geometry for reinstatement.
	if _, err := pool.Exec(ctx, `UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, actID); err != nil {
		t.Fatalf("set exclude_from_heatmap: %v", err)
	}
	if err := db.RebuildActivityHeatmapAtomic(ctx, userID, actID); err != nil {
		t.Fatalf("RebuildActivityHeatmapAtomic (excluded): %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM heatmap_lines WHERE activity_id = $1`, actID).Scan(&lineCount); err != nil {
		t.Fatalf("count heatmap_lines after exclude: %v", err)
	}
	if lineCount != 1 || heatmapPermitted(t, db, userID, actID) {
		t.Fatalf("excluded recording must be hidden but retain one line, got %d", lineCount)
	}
}

// The backfill adds missing rows, keeps those of excluded activities and
// leaves the rest alone, also a track without a line besides a jump of the GPS
// position. It draws a track that a privacy zone masks completely. It neither
// writes the former point table nor treats an activity without points as out of
// date.
func TestBackfillHeatmapAll(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	userID, otherID := insertGroupRefreshTestUser(t, db), insertGroupRefreshTestUser(t, db)
	insert := func(owner, flags string) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO activities (id, user_id, sport_type, started_at, has_gps, exclude_from_heatmap)
			VALUES ($1, $2, 'running', NOW(), true, $3 = 'excluded')`, id, owner, flags); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count, track_public)
			SELECT $1, l, l, ST_Envelope(l), 2, CASE WHEN $2 = 'masked' THEN ST_GeomFromText('MULTILINESTRING EMPTY', 4326) END
			FROM (SELECT ST_GeomFromText(CASE WHEN $2 = 'jump' THEN 'LINESTRING(11 47, 12 48)' ELSE 'LINESTRING(11 47, 11.01 47.01)' END, 4326) AS l) line`, id, flags); err != nil {
			t.Fatal(err)
		}
		return id
	}
	missing, kept, excluded := insert(userID, ""), insert(userID, ""), insert(userID, "")
	masked, jump, foreign := insert(userID, "masked"), insert(userID, "jump"), insert(otherID, "")
	for _, id := range []string{kept, excluded} {
		if err := db.RebuildActivityHeatmapAtomic(ctx, userID, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, excluded); err != nil {
		t.Fatal(err)
	}
	if err := db.RebuildActivityHeatmapAtomic(ctx, userID, foreign); err != nil {
		t.Fatal(err)
	}

	if n, err := db.BackfillHeatmapAll(ctx, userID); err != nil || n != 2 {
		t.Fatalf("backfill = %d, %v; want the two activities without rows", n, err)
	}
	for id, want := range map[string]int{missing: 1, kept: 1, excluded: 1, masked: 1, jump: 0, foreign: 0} {
		if got := heatmapLineCount(t, db, id); got != want {
			t.Errorf("activity %s: %d lines, want %d", id, got, want)
		}
	}
	if n, err := db.BackfillHeatmapAll(ctx, userID); err != nil || n != 0 {
		t.Errorf("second backfill = %d, %v; want nothing to do", n, err)
	}
	var points int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM heatmap_points WHERE user_id IN ($1, $2)`, userID, otherID).Scan(&points); err != nil || points != 0 {
		t.Errorf("%d heatmap points, %v; want none", points, err)
	}
}

func TestInsertWeatherReadings_MissingActivityNoOp(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	lat, lng, tempC := 47.0, 11.0, 15.0
	cond := "sonnig"
	readings := []model.WeatherReading{{
		ReadingType: "start",
		RecordedAt:  time.Now().UTC(),
		Lat:         &lat,
		Lng:         &lng,
		TempC:       &tempC,
		Condition:   &cond,
	}}
	if err := db.InsertWeatherReadings(context.Background(), uuid.NewString(), readings); err != nil {
		t.Fatalf("InsertWeatherReadings for missing activity returned error: %v", err)
	}
}

// A rebuild that fails keeps the stored lines, and the backfill reports it.
func TestRebuildActivityHeatmap_FailureKeepsLines(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	userID := insertGroupRefreshTestUser(t, db)
	actID := insertGroupRefreshTestActivity(t, db, userID, insertGroupRefreshTestGear(t, db, userID), time.Now(), 1000, 300)
	if err := db.RebuildActivityHeatmapAtomic(ctx, userID, actID); err != nil {
		t.Fatal(err)
	}
	before := heatmapLineCount(t, db, actID)
	if before == 0 {
		t.Fatal("the activity has no lines")
	}
	failing := &DB{Pool: testdb.OpenFailing(t, "INSERT INTO heatmap_lines")}
	if err := failing.RebuildActivityHeatmapAtomic(ctx, userID, actID); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want that of the failed insert", err)
	}
	if got := heatmapLineCount(t, db, actID); got != before {
		t.Errorf("%d lines, want the %d stored ones", got, before)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM heatmap_lines WHERE activity_id = $1`, actID); err != nil {
		t.Fatal(err)
	}
	if n, err := failing.BackfillHeatmapAll(ctx, userID); n != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("backfill = %d, %v; want the error of the failed insert", n, err)
	}
}

// Settings that cannot be read are an error. Only an unknown user gets the
// defaults.
func TestGetHeatmapSettings_UnreadableIsNoDefault(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	failing := &DB{Pool: testdb.OpenFailing(t, "teleport_threshold_m")}
	if s, err := failing.GetHeatmapSettings(ctx, uuid.NewString()); !errors.Is(err, context.Canceled) {
		t.Errorf("settings = %+v, %v; want the error", s, err)
	}
	if s, err := db.GetHeatmapSettings(ctx, uuid.NewString()); err != nil || s.TeleportThresholdM != 2000 || !s.TeleportFilterMap || !s.TeleportFilterActivity {
		t.Errorf("settings of an unknown user = %+v, %v; want the defaults", s, err)
	}
}

// A multisport activity can be excluded while the rows of a part are rebuilt.
// The lines must be stored and already hidden when the writer commits.
func TestRebuildActivityHeatmap_ParentExcludedMeanwhile(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := &DB{Pool: testdb.Open(t)}
	userID := insertGroupRefreshTestUser(t, db)
	parent, leg := uuid.NewString(), uuid.NewString()
	for _, id := range []string{parent, leg} {
		if _, err := db.Pool.Exec(ctx, `INSERT INTO activities (id, user_id, sport_type, started_at, has_gps, parent_id)
			VALUES ($1, $2, 'running', NOW(), true, NULLIF($3::uuid, $1::uuid))`, id, userID, parent); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
		SELECT $1, l, l, ST_Envelope(l), 2 FROM (SELECT ST_GeomFromText('LINESTRING(11 47, 11.01 47.01)', 4326) AS l) line`, leg); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	// The rebuild waits here when it stores rows, after it has decided to.
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- db.RebuildActivityHeatmapAtomic(ctx, userID, leg) }()
	for blocked := false; !blocked; time.Sleep(10 * time.Millisecond) {
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, parent); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := heatmapLineCount(t, db, leg); n != 1 || heatmapPermitted(t, db, userID, leg) {
		t.Errorf("excluded leg must be hidden but retain one line, got %d", n)
	}
}

func heatmapPermitted(t *testing.T, db *DB, user, id string) bool {
	t.Helper()
	var permitted bool
	if err := db.Pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM skadia_map_recordings($1,ARRAY[$2::uuid]) r
		JOIN heatmap_lines h USING(activity_id) WHERE r.activity_id=$2 AND r.permitted)`, user, id).Scan(&permitted); err != nil {
		t.Fatal(err)
	}
	return permitted
}

// The heatmap draws what counts there: not the parts of an excluded multisport
// activity, and a fused recording instead of its sources.
func TestHeatmapFollowsCounting(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	userID := insertGroupRefreshTestUser(t, db)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	insert := func(parent *string) string {
		t.Helper()
		id := uuid.NewString()
		exec(`INSERT INTO activities (id, user_id, sport_type, started_at, has_gps, parent_id) VALUES ($1, $2, 'running', NOW(), true, $3)`, id, userID, parent)
		exec(`INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
			SELECT $1, l, l, ST_Envelope(l), 2 FROM (SELECT ST_GeomFromText('LINESTRING(11 47, 11.01 47.01)', 4326) AS l) line`, id)
		return id
	}
	// The rows after the job has handled the changes.
	drawn := func(step string, want map[string]bool) {
		t.Helper()
		applyCountingChanges(t, db, userID)
		for id, w := range want {
			if got := heatmapPermitted(t, db, userID, id); got != w {
				t.Errorf("%s: activity %s drawn = %v, want %v", step, id, got, w)
			}
		}
	}

	parent := insert(nil)
	leg, otherLeg := insert(&parent), insert(&parent)
	if _, err := db.BackfillHeatmapAll(t.Context(), userID); err != nil {
		t.Fatal(err)
	}
	drawn("nothing excluded", map[string]bool{leg: true, otherLeg: true})
	exec(`UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, parent)
	drawn("multisport activity excluded", map[string]bool{parent: false, leg: false, otherLeg: false})
	exec(`UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, leg)
	exec(`UPDATE activities SET exclude_from_heatmap = false WHERE id = $1`, parent)
	drawn("one part excluded", map[string]bool{parent: false, leg: false, otherLeg: true})

	source, merged := insert(nil), insert(nil)
	if err := db.RebuildActivityHeatmapAtomic(t.Context(), userID, source); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, merged, source, userID)
	drawn("fused", map[string]bool{source: false, merged: true})
	exec(`UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, merged)
	drawn("fused recording excluded", map[string]bool{source: false, merged: false})
	exec(`DELETE FROM activity_fusion_memberships WHERE merged_id = $1`, merged)
	drawn("fusion undone", map[string]bool{source: true, merged: false})
}

package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func readTrackPublicMultiLineStringMigration(t *testing.T, suffix string) string {
	t.Helper()
	matches, err := filepath.Glob("*_track_public_multilinestring." + suffix + ".sql")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("expected 1 track_public_multilinestring %s file, got %v", suffix, matches)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("read %s: %v", matches[0], err)
	}
	return string(b)
}

// trackPublicSandbox opens a transaction with a private schema holding
// structural copies of the tables the migration reads and writes, with
// track_public in its pre-migration LineString type, and puts that schema
// first on the search_path. The migration then works inside the sandbox
// (tables and functions), and everything is rolled back at cleanup.
func trackPublicSandbox(t *testing.T) (context.Context, pgx.Tx, string) {
	t.Helper()
	pool := migrationTestPool(t)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })

	schema := "mig_track_public_" + uuid.NewString()[:8]
	stmts := []string{
		`CREATE SCHEMA ` + schema,
		`SET LOCAL search_path = ` + schema + `, public`,
	}
	for _, table := range []string{"users", "activities", "activity_tracks", "user_privacy_zones", "heatmap_lines", "heatmap_points", "terra_incognita_cache"} {
		stmts = append(stmts,
			`CREATE TABLE `+schema+`.`+table+` (LIKE public.`+table+` INCLUDING DEFAULTS)`)
	}
	stmts = append(stmts,
		`ALTER TABLE `+schema+`.activity_tracks ALTER COLUMN track_public TYPE geometry(LineString, 4326) USING NULL`)
	for _, stmt := range stmts {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("sandbox setup %q: %v", stmt, err)
		}
	}
	return ctx, tx, schema
}

func trackPublicColumnType(t *testing.T, ctx context.Context, tx pgx.Tx, schema string) string {
	t.Helper()
	var typ string
	if err := tx.QueryRow(ctx, `
		SELECT format_type(atttypid, atttypmod)
		FROM pg_attribute
		WHERE attrelid = ($1 || '.activity_tracks')::regclass AND attname = 'track_public'`,
		schema).Scan(&typ); err != nil {
		t.Fatalf("read track_public type: %v", err)
	}
	return typ
}

func TestMigration_TrackPublicMultiLineString_AppliedSchema(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	var typ string
	if err := pool.QueryRow(ctx, `
		SELECT format_type(atttypid, atttypmod)
		FROM pg_attribute
		WHERE attrelid = 'public.activity_tracks'::regclass AND attname = 'track_public'`,
	).Scan(&typ); err != nil {
		t.Fatalf("read track_public type: %v", err)
	}
	if typ != "geometry(MultiLineString,4326)" {
		t.Fatalf("track_public type = %s, want geometry(MultiLineString,4326)", typ)
	}
	for _, sig := range []string{
		"public.skadia_privacy_zones_geom(uuid)",
		"public.skadia_privacy_mask_track(geometry, geometry)",
		"public.skadia_heatmap_track_lines(geometry, double precision)",
	} {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regprocedure($1) IS NOT NULL`, sig).Scan(&exists); err != nil || !exists {
			t.Fatalf("function %s missing (err=%v)", sig, err)
		}
	}
}

// The up migration repairs stored data: tracks of users with an active zone
// are re-masked with every outside part, stale heatmap rows (built from the
// full track or from a truncated masked track) are rebuilt, and track_public
// of users without an active zone is cleared. The down migration keeps the
// longest part.
func TestMigration_TrackPublicMultiLineString_RepairAndRollback(t *testing.T) {
	ctx, tx, schema := trackPublicSandbox(t)

	zoneUser, plainUser := uuid.NewString(), uuid.NewString()
	split, untouched, masked, excluded, plain := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()

	// Straight synthetic track along lat 47.0 from lon 11.000 to 11.020; the
	// zone at lon 11.010 (200 m) masks its middle.
	const straight = `ST_GeomFromText('LINESTRING(11 47,11.005 47,11.01 47,11.015 47,11.02 47)', 4326)`
	const zoneCore = `ST_Buffer(ST_SetSRID(ST_MakePoint(11.01, 47), 4326)::geography, 199)::geometry`

	setup := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users (id, username, email, email_verified, registration_source, heatmap_sample_interval_m)
		  VALUES ($1, 'mig-tp-zone', 'mig-tp-zone@example.com', true, 'test', 20),
		         ($2, 'mig-tp-plain', 'mig-tp-plain@example.com', true, 'test', 50)`,
			[]any{zoneUser, plainUser}},
		{`INSERT INTO activities (id, user_id, sport_type, title, started_at, has_gps, exclude_from_heatmap, is_group_secondary)
		  VALUES ($1, $6, 'cycling', 'split', now(), true, false, false),
		         ($2, $6, 'cycling', 'untouched', now(), true, false, false),
		         ($3, $6, 'cycling', 'masked', now(), true, false, false),
		         ($4, $6, 'cycling', 'excluded', now(), true, true, false),
		         ($5, $7, 'cycling', 'plain', now(), true, false, false)`,
			[]any{split, untouched, masked, excluded, plain, zoneUser, plainUser}},
		{`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		  VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint(11.01, 47), 4326), 200, true),
		         ($2, 'Old zone', 'circle', ST_SetSRID(ST_MakePoint(11.01, 47), 4326), 200, false)`,
			[]any{zoneUser, plainUser}},
		// split: old code kept only the longest outside part.
		{`INSERT INTO activity_tracks (activity_id, track_full, track_public)
		  VALUES ($1, ` + straight + `, ST_GeomFromText('LINESTRING(11 47,11.005 47,11.00737 47)', 4326))`,
			[]any{split}},
		// untouched: far from the zone; masking had failed, track_public NULL.
		{`INSERT INTO activity_tracks (activity_id, track_full, track_public)
		  VALUES ($1, ST_GeomFromText('LINESTRING(12 47,12.01 47)', 4326), NULL)`, []any{untouched}},
		// masked: completely inside the zone.
		{`INSERT INTO activity_tracks (activity_id, track_full, track_public)
		  VALUES ($1, ST_GeomFromText('LINESTRING(11.0099 47,11.0101 47)', 4326), NULL)`, []any{masked}},
		{`INSERT INTO activity_tracks (activity_id, track_full, track_public)
		  VALUES ($1, ` + straight + `, NULL)`, []any{excluded}},
		// plain: the zone was deactivated but a truncated track_public remained.
		{`INSERT INTO activity_tracks (activity_id, track_full, track_public)
		  VALUES ($1, ` + straight + `, ST_GeomFromText('LINESTRING(11 47,11.005 47)', 4326))`, []any{plain}},
		// Stale heatmap rows: the full track (leaks the zone) for every activity.
		{`INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
		  SELECT a.user_id, a.id, a.sport_type, t.track_full, ST_Transform(t.track_full, 3857), now()::date
		  FROM activities a JOIN activity_tracks t ON t.activity_id = a.id`, nil},
		{`INSERT INTO terra_incognita_cache (user_id, radius_m, rings) VALUES ($1::text, 100, '{}')`,
			[]any{zoneUser}},
		{`INSERT INTO heatmap_points (user_id, activity_id, sport_type, activity_date, geom)
		  SELECT a.user_id, a.id, a.sport_type, now()::date, ST_StartPoint(t.track_full)
		  FROM activities a JOIN activity_tracks t ON t.activity_id = a.id`, nil},
	}
	for _, s := range setup {
		if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
			t.Fatalf("setup %q: %v", s.sql, err)
		}
	}
	var untouchedLineID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM heatmap_lines WHERE activity_id = $1`, untouched).Scan(&untouchedLineID); err != nil {
		t.Fatalf("read untouched heatmap line: %v", err)
	}

	if _, err := tx.Exec(ctx, readTrackPublicMultiLineStringMigration(t, "up")); err != nil {
		t.Fatalf("up migration: %v", err)
	}
	if typ := trackPublicColumnType(t, ctx, tx, schema); typ != "geometry(MultiLineString,4326)" {
		t.Fatalf("track_public type after up = %s", typ)
	}

	type state struct {
		publicWKT              *string
		parts                  *int
		lines, points          int
		linesInZone, ptsInZone int
		missing3857            int
	}
	read := func(activityID string) state {
		t.Helper()
		var s state
		if err := tx.QueryRow(ctx, `
			SELECT ST_AsText(t.track_public), ST_NumGeometries(t.track_public),
			       (SELECT COUNT(*) FROM heatmap_lines h WHERE h.activity_id = t.activity_id),
			       (SELECT COUNT(*) FROM heatmap_points p WHERE p.activity_id = t.activity_id),
			       (SELECT COUNT(*) FROM heatmap_lines h WHERE h.activity_id = t.activity_id
			          AND ST_Intersects(h.geom, `+zoneCore+`)),
			       (SELECT COUNT(*) FROM heatmap_points p WHERE p.activity_id = t.activity_id
			          AND ST_Intersects(p.geom, `+zoneCore+`)),
			       (SELECT COUNT(*) FROM heatmap_lines h WHERE h.activity_id = t.activity_id
			          AND h.geom_3857 IS NULL)
			FROM activity_tracks t WHERE t.activity_id = $1`, activityID,
		).Scan(&s.publicWKT, &s.parts, &s.lines, &s.points, &s.linesInZone, &s.ptsInZone, &s.missing3857); err != nil {
			t.Fatalf("read state of %s: %v", activityID, err)
		}
		return s
	}

	if s := read(split); s.parts == nil || *s.parts != 2 || s.lines != 2 || s.points == 0 ||
		s.linesInZone != 0 || s.ptsInZone != 0 || s.missing3857 != 0 {
		t.Fatalf("split after up: parts=%v lines=%d points=%d linesInZone=%d pointsInZone=%d missing3857=%d; want 2 parts, 2 lines, points, nothing in the zone",
			s.parts, s.lines, s.points, s.linesInZone, s.ptsInZone, s.missing3857)
	}
	if s := read(untouched); s.publicWKT == nil || *s.publicWKT != "MULTILINESTRING((12 47,12.01 47))" || s.lines != 1 {
		t.Fatalf("untouched after up: track_public=%v lines=%d; want the full track and its heatmap line", s.publicWKT, s.lines)
	}
	var untouchedKept bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM heatmap_lines WHERE id = $1)`, untouchedLineID).Scan(&untouchedKept); err != nil || !untouchedKept {
		t.Fatalf("heatmap line of an activity outside every zone was rebuilt (kept=%v, err=%v)", untouchedKept, err)
	}
	if s := read(masked); s.publicWKT == nil || *s.publicWKT != "MULTILINESTRING EMPTY" || s.lines != 0 || s.points != 0 {
		t.Fatalf("masked after up: track_public=%v lines=%d points=%d; want MULTILINESTRING EMPTY and no heatmap rows", s.publicWKT, s.lines, s.points)
	}
	if s := read(excluded); s.lines != 0 || s.points != 0 {
		t.Fatalf("excluded after up: lines=%d points=%d; want stale rows removed and none rebuilt", s.lines, s.points)
	}
	// The plain user's zone is inactive, so the rebuilt line is the full track
	// and crosses the former zone.
	if s := read(plain); s.publicWKT != nil || s.lines != 1 || s.points == 0 || s.linesInZone != 1 {
		t.Fatalf("plain after up: track_public=%v lines=%d points=%d linesInZone=%d; want NULL and the full track rebuilt",
			s.publicWKT, s.lines, s.points, s.linesInZone)
	}
	// The plain user's 50 m sampling interval applies: four ~380 m segments
	// sampled at ≤ 50 m give 33 points.
	if s := read(plain); s.points < 30 || s.points > 40 {
		t.Fatalf("plain heatmap_points = %d, want about 32 for a 50 m interval", s.points)
	}

	var cached bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM terra_incognita_cache WHERE user_id = $1::text)`, zoneUser).Scan(&cached); err != nil || cached {
		t.Fatalf("terra incognita cache of a rebuilt user kept (cached=%v, err=%v)", cached, err)
	}

	if _, err := tx.Exec(ctx, readTrackPublicMultiLineStringMigration(t, "down")); err != nil {
		t.Fatalf("down migration: %v", err)
	}
	if typ := trackPublicColumnType(t, ctx, tx, schema); typ != "geometry(LineString,4326)" {
		t.Fatalf("track_public type after down = %s", typ)
	}
	var splitWKT, maskedWKT string
	if err := tx.QueryRow(ctx, `SELECT ST_AsText(track_public) FROM activity_tracks WHERE activity_id = $1`, masked).Scan(&maskedWKT); err != nil {
		t.Fatalf("read masked after down: %v", err)
	}
	if maskedWKT != "LINESTRING EMPTY" {
		t.Fatalf("masked after down = %s, want LINESTRING EMPTY", maskedWKT)
	}
	var splitHitsZone bool
	if err := tx.QueryRow(ctx, `
		SELECT GeometryType(track_public), ST_Intersects(track_public, `+zoneCore+`)
		FROM activity_tracks WHERE activity_id = $1`, split).Scan(&splitWKT, &splitHitsZone); err != nil {
		t.Fatalf("read split after down: %v", err)
	}
	if splitWKT != "LINESTRING" || splitHitsZone {
		t.Fatalf("split after down: type=%s hitsZone=%v; want one LineString part outside the zone", splitWKT, splitHitsZone)
	}
	for _, fn := range []string{"skadia_privacy_zones_geom(uuid)", "skadia_privacy_mask_track(geometry, geometry)", "skadia_heatmap_track_lines(geometry, double precision)"} {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT to_regprocedure($1 || '.' || $2) IS NOT NULL`, schema, fn).Scan(&exists); err != nil {
			t.Fatalf("check %s: %v", fn, err)
		}
		if exists {
			t.Fatalf("function %s still exists after down", fn)
		}
	}
}

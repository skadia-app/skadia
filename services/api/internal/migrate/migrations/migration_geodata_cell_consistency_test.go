package migrations_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

var cellConsistencyScheduleColumns = []string{"update_interval", "update_weekday", "update_day", "update_hour"}

func cellConsistencyColumnExists(t *testing.T, ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, table, column string) bool {
	t.Helper()
	var exists bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM information_schema.columns
		                WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2)`,
		table, column).Scan(&exists); err != nil {
		t.Fatalf("check column %s.%s: %v", table, column, err)
	}
	return exists
}

func TestMigration_GeodataCellConsistency_Schema(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	if !cellConsistencyColumnExists(t, ctx, pool, "geo_artifacts", "cleanup_requested_at") {
		t.Fatal("expected column geo_artifacts.cleanup_requested_at")
	}
	for _, c := range cellConsistencyScheduleColumns {
		if cellConsistencyColumnExists(t, ctx, pool, "osm_import_regions", c) {
			t.Fatalf("column osm_import_regions.%s still exists", c)
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	check := func(name string, wantOK bool, ops []string) {
		t.Helper()
		if _, err := tx.Exec(ctx, "SAVEPOINT sp"); err != nil {
			t.Fatalf("savepoint: %v", err)
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO geo_areas (id, kind, label, min_lon, min_lat, max_lon, max_lat, features, requested_ops)
			VALUES ('mig-cc-area', 'catalog', 'A', 0, 0, 1, 1, '{osm_data}', $1)`, ops)
		if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp"); rbErr != nil {
			t.Fatalf("rollback to savepoint: %v", rbErr)
		}
		if wantOK && err != nil {
			t.Fatalf("%s: rejected: %v", name, err)
		}
		if !wantOK && err == nil {
			t.Fatalf("%s: accepted, want violation", name)
		}
	}
	check("rebuild_outdated", true, []string{"rebuild_outdated"})
	check("every op", true, []string{"reimport", "rebuild", "rebuild_outdated", "redownload", "redownload_if_too_old", "delete", "remove_osm"})
	check("unknown op", false, []string{"cleanup"})

	if _, err := tx.Exec(ctx, `
		INSERT INTO geo_artifacts (kind, cell, state, origin, cleanup_requested_at)
		VALUES ('routing_tile', '47_11', 'present', 'adopted', now())`); err != nil {
		t.Fatalf("insert artifact with cleanup request: %v", err)
	}
}

func TestMigration_GeodataCellConsistency_DownUp(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	upSQL, downSQL := migrationSQLFilesByTopic(t, "geodata_cell_consistency")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `
		INSERT INTO geo_areas (id, kind, label, min_lon, min_lat, max_lon, max_lat, features, requested_ops, desired_rev, applied_rev)
		VALUES ('mig-cc-down', 'catalog', 'A', 0, 0, 1, 1, '{osm_data}', '{rebuild_outdated,reimport}', 2, 1)`); err != nil {
		t.Fatalf("insert area: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO geo_artifacts (kind, cell, state, origin, input_version, cleanup_requested_at)
		VALUES ('routing_tile', '47_11', 'present', 'build', 'v1', now())`); err != nil {
		t.Fatalf("insert artifact: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO server_settings (key, value, encrypted, updated_at)
		VALUES ('geodata.cleanup_intermediate.source', '2026-12-01T00:00:00Z', false, now()),
		       ('geodata.cleanup_intermediate_other', 'kept', false, now())`); err != nil {
		t.Fatalf("insert intermediate cleanup request: %v", err)
	}

	// A recorded segment build capability and a planned area change with
	// a finished run; another schedule stays.
	var plannedID, otherID string
	if _, err := tx.Exec(ctx, `
		INSERT INTO server_settings (key, value, encrypted, updated_at)
		VALUES ('geodata.segment_build_available', '{"w":{"available":true}}', false, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`); err != nil {
		t.Fatalf("insert segment build record: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO task_schedules (task_key, scope, kind, run_at, params)
		VALUES ('geodata.change_area', 'system', 'once', now() + interval '1 day', '{"area_id":"mig-cc-down"}')
		RETURNING id`).Scan(&plannedID); err != nil {
		t.Fatalf("insert planned change: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO task_schedules (task_key, scope, kind, interval_seconds)
		VALUES ('mig-cc-other', 'system', 'interval', 3600)
		RETURNING id`).Scan(&otherID); err != nil {
		t.Fatalf("insert other schedule: %v", err)
	}
	var runID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status, task_key, schedule_id, triggered_by, attempt, finished_at)
		VALUES ('system', 'geodata.change_area', 'completed', 'geodata.change_area', $1, 'schedule', 1, now())
		RETURNING id`, plannedID).Scan(&runID); err != nil {
		t.Fatalf("insert run: %v", err)
	}

	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down.sql failed: %v", err)
	}
	var left int
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM server_settings WHERE key = 'geodata.segment_build_available')
		     + (SELECT count(*) FROM task_schedules WHERE task_key = 'geodata.change_area')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("segment build record or planned changes left after down.sql: %d %v", left, err)
	}
	var otherLeft bool
	var runSchedule *string
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM task_schedules WHERE id = $1),
		       (SELECT schedule_id::text FROM background_jobs WHERE id = $2)`, otherID, runID).Scan(&otherLeft, &runSchedule); err != nil {
		t.Fatalf("read schedules: %v", err)
	}
	if !otherLeft || runSchedule != nil {
		t.Fatalf("after down.sql: other schedule kept %v, run's schedule %v", otherLeft, runSchedule)
	}
	if cellConsistencyColumnExists(t, ctx, tx, "geo_artifacts", "cleanup_requested_at") {
		t.Fatal("geo_artifacts.cleanup_requested_at still exists after down.sql")
	}
	var ops []string
	if err := tx.QueryRow(ctx, `SELECT requested_ops FROM geo_areas WHERE id = 'mig-cc-down'`).Scan(&ops); err != nil {
		t.Fatalf("read ops: %v", err)
	}
	if !slices.Equal(ops, []string{"reimport"}) {
		t.Fatalf("requested_ops after down = %v, want [reimport]", ops)
	}
	var requests []string
	rows, err := tx.Query(ctx, `SELECT key FROM server_settings WHERE key LIKE 'geodata.cleanup%' ORDER BY key`)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if requests, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if !slices.Equal(requests, []string{"geodata.cleanup_intermediate_other"}) {
		t.Fatalf("cleanup keys after down = %v, want only the unrelated key", requests)
	}
	if _, err := tx.Exec(ctx, "SAVEPOINT sp"); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	_, err = tx.Exec(ctx, `UPDATE geo_areas SET requested_ops = '{rebuild_outdated}' WHERE id = 'mig-cc-down'`)
	if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp"); rbErr != nil {
		t.Fatalf("rollback to savepoint: %v", rbErr)
	}
	if err == nil {
		t.Fatal("rebuild_outdated accepted after down.sql")
	}

	// The schedule columns are back with the defaults they had.
	if _, err := tx.Exec(ctx, `
		INSERT INTO osm_import_regions (region_id, label, continent, status)
		VALUES ('mig-cc-region', 'R', 'europe', 'imported')`); err != nil {
		t.Fatalf("insert region: %v", err)
	}
	var (
		interval                string
		weekday, day, hourOfDay int
	)
	if err := tx.QueryRow(ctx, `
		SELECT update_interval, update_weekday, update_day, update_hour
		  FROM osm_import_regions WHERE region_id = 'mig-cc-region'`).
		Scan(&interval, &weekday, &day, &hourOfDay); err != nil {
		t.Fatalf("read schedule columns: %v", err)
	}
	if interval != "manual" || weekday != 1 || day != 1 || hourOfDay != 3 {
		t.Fatalf("schedule defaults = (%q, %d, %d, %d), want (manual, 1, 1, 3)", interval, weekday, day, hourOfDay)
	}

	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("up.sql failed: %v", err)
	}
	if !cellConsistencyColumnExists(t, ctx, tx, "geo_artifacts", "cleanup_requested_at") {
		t.Fatal("geo_artifacts.cleanup_requested_at missing after up.sql")
	}
	for _, c := range cellConsistencyScheduleColumns {
		if cellConsistencyColumnExists(t, ctx, tx, "osm_import_regions", c) {
			t.Fatalf("osm_import_regions.%s still exists after up.sql", c)
		}
	}
	var version *string
	if err := tx.QueryRow(ctx, `SELECT input_version FROM geo_artifacts WHERE kind = 'routing_tile' AND cell = '47_11'`).Scan(&version); err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if version == nil || *version != "v1" {
		t.Fatalf("input_version after down/up = %v, want v1", version)
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET requested_ops = '{rebuild_outdated}' WHERE id = 'mig-cc-down'`); err != nil {
		t.Fatalf("rebuild_outdated rejected after up.sql: %v", err)
	}
}
